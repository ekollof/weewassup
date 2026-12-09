package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const reactionSummarySQL = `COALESCE((
    SELECT group_concat(emoji || ' ' || n, ' · ')
    FROM (SELECT emoji, COUNT(*) AS n FROM reactions r
          WHERE r.chat = m.chat AND r.message_id = m.id AND r.emoji <> ''
          GROUP BY emoji ORDER BY emoji)
), '')`

type messageReaction struct {
	chat, id, reactor, emoji string
	ts                       int64
	eventID                  string
}

func validReaction(emoji string) bool {
	return len(emoji) <= 64 && strings.IndexFunc(emoji, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) < 0
}

func (s *Store) setReaction(r messageReaction) (bool, error) {
	if r.chat == "" || r.id == "" || r.reactor == "" || r.ts <= 0 || !validReaction(r.emoji) {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep removals so older history cannot bring a removed reaction back.
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`
INSERT INTO reactions (chat, message_id, reactor, emoji, ts) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(chat, message_id, reactor) DO UPDATE SET emoji = excluded.emoji, ts = excluded.ts
WHERE excluded.ts > reactions.ts
   OR (excluded.ts = reactions.ts AND excluded.emoji = '' AND reactions.emoji <> '')`,
		r.chat, r.id, r.reactor, r.emoji, r.ts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	// Older versions could store this event as a standalone message.
	// Only remove the event's placeholder, never the message it targets.
	if r.eventID != "" && r.eventID != r.id {
		_, err = tx.Exec(`DELETE FROM messages WHERE chat = ? AND id = ? AND text = ?`,
			r.chat, r.eventID, unsupportedMessageText)
		if err != nil {
			return false, err
		}
	}
	return n > 0, tx.Commit()
}

func (s *Store) reactionTarget(chat, id string) (Message, error) {
	m := Message{Chat: chat}
	err := s.db.QueryRow(`
SELECT id, sender, from_me, text, `+reactionSummarySQL+`
FROM messages m WHERE chat = ? AND id <> '' AND text <> ?
  AND (m.expires_at = 0 OR m.expires_at > CAST(strftime('%s','now') AS INTEGER))
  AND (? = '' OR id = ?)
ORDER BY ts DESC, rowid DESC LIMIT 1`, chat, unsupportedMessageText, id, id).
		Scan(&m.ID, &m.Sender, &m.FromMe, &m.Text, &m.Reactions)
	return m, err
}

func (a *App) applyReaction(r messageReaction) {
	a.reactionsMu.Lock()
	defer a.reactionsMu.Unlock()
	changed, err := a.store.setReaction(r)
	if err != nil {
		log.Printf("store reaction: %v", err)
		return
	}
	if !changed {
		return
	}
	m, err := a.store.reactionTarget(r.chat, r.id)
	if err == nil {
		a.hub.broadcast(eventMessage{Event: "reactions", Message: m})
	}
}

func (a *App) reactionAuthor(sender types.JID, fromMe bool) string {
	if fromMe {
		return "me"
	}
	sender = sender.ToNonAD()
	if sender.Server == types.HiddenUserServer && a.cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, sender); err == nil && !pn.IsEmpty() {
			return pn.ToNonAD().String()
		}
	}
	return sender.String()
}

func (a *App) handleReaction(evt *events.Message) bool {
	m := unwrapContent(evt.Message)
	reaction := m.GetReactionMessage()
	target := reaction.GetKey()
	if encrypted := m.GetEncReactionMessage(); encrypted != nil {
		if a.cli == nil {
			return true
		}
		target = encrypted.GetTargetMessageKey()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var err error
		reaction, err = a.cli.DecryptReaction(ctx, &events.Message{Info: evt.Info, Message: m})
		if err != nil {
			log.Printf("could not decrypt message reaction")
			return true
		}
	}
	if reaction == nil {
		return false
	}
	ts := reaction.GetSenderTimestampMS()
	if ts <= 0 {
		ts = evt.Info.Timestamp.UnixMilli()
	}
	a.applyReaction(messageReaction{evt.Info.Chat.String(), target.GetID(),
		a.reactionAuthor(evt.Info.Sender, evt.Info.IsFromMe), reaction.GetText(), ts, evt.Info.ID})
	return true
}

func (a *App) ingestHistoryReactions(chat types.JID, wm *waWeb.WebMessageInfo) {
	m := unwrapContent(wm.GetMessage())
	if (m.GetReactionMessage() != nil || m.GetEncReactionMessage() != nil) && a.cli != nil {
		if evt, err := a.cli.ParseWebMessage(chat, wm); err == nil {
			a.handleReaction(evt)
		}
	}
	for _, reaction := range wm.GetReactions() {
		key := reaction.GetKey()
		if key == nil {
			continue
		}
		sender := chat
		if chat.Server == types.GroupServer && !key.GetFromMe() {
			var err error
			sender, err = parseJID(key.GetParticipant())
			if err != nil {
				continue
			}
		}
		ts := reaction.GetSenderTimestampMS()
		if ts <= 0 {
			ts = unixFromWA(wm.GetMessageTimestamp()) * 1000
		}
		a.applyReaction(messageReaction{chat.String(), wm.GetKey().GetID(),
			a.reactionAuthor(sender, key.GetFromMe()), reaction.GetText(), ts, key.GetID()})
	}
}

func (a *App) sendReaction(ctx context.Context, chat, id, emoji string) error {
	if !validReaction(emoji) {
		return fmt.Errorf("use a single emoji without spaces")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	target, err := a.store.reactionTarget(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("no matching message in local history")
	}
	if err != nil {
		return err
	}
	ts := time.Now().UnixMilli()
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		var sender types.JID
		if !target.FromMe {
			sender, err = parseJID(target.Sender)
			if err != nil || sender.Server == types.GroupServer {
				return fmt.Errorf("the original sender is unavailable")
			}
		}
		msg := a.cli.BuildReaction(jid, sender, target.ID, emoji)
		ts = msg.GetReactionMessage().GetSenderTimestampMS()
		var extra whatsmeow.SendRequestExtra
		if jid.Server == types.GroupServer {
			announcement, err := a.reactionAnnouncementGroup(ctx, jid)
			if err != nil {
				return err
			}
			if announcement {
				if target.FromMe {
					sender, _ = parseJID(target.Sender)
					if sender.IsEmpty() {
						sender = a.cli.Store.GetLID()
					}
				}
				info := &types.MessageInfo{
					MessageSource: types.MessageSource{Chat: jid, Sender: sender.ToNonAD(),
						IsFromMe: target.FromMe, IsGroup: true},
					ID: target.ID,
				}
				encrypted, err := a.cli.EncryptReaction(ctx, info, msg.ReactionMessage)
				if err != nil {
					return fmt.Errorf("encrypt announcement group reaction: %w", err)
				}
				msg.EncReactionMessage, msg.ReactionMessage = encrypted, nil
				extra.Meta = &types.MsgMetaInfo{DeprecatedLIDSession: new(false)}
			}
		}
		if _, err := a.cli.SendMessage(ctx, jid, msg, extra); err != nil {
			return err
		}
	}
	a.applyReaction(messageReaction{chat, target.ID, "me", emoji, ts, ""})
	return nil
}

func (a *App) reactionAnnouncementGroup(ctx context.Context, jid types.JID) (bool, error) {
	a.mu.Lock()
	announcement, ok := a.groupAnnouncements[jid.String()]
	a.mu.Unlock()
	if ok {
		return announcement, nil
	}
	info, err := a.cli.GetGroupInfo(ctx, jid)
	if err != nil {
		return false, fmt.Errorf("load group info: %w", err)
	}
	announcement = info.IsAnnounce && info.IsDefaultSubGroup
	a.mu.Lock()
	a.groupAnnouncements[jid.String()] = announcement
	a.mu.Unlock()
	return announcement, nil
}
