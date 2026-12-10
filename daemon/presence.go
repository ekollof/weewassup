package main

import (
	"context"
	"log"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// SubscribePresence starts receiving presence updates for one direct chat.
// WhatsApp requires a per-contact subscription, so this runs when the user
// focuses a chat. Requests are throttled and failures are cosmetic.
func (a *App) SubscribePresence(ctx context.Context, chat string) {
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() {
		return
	}
	jid, err := parseJID(chat)
	if err != nil || jid.Server == types.GroupServer ||
		jid.Server == types.NewsletterServer {
		return
	}
	jid = jid.ToNonAD()
	target := jid
	if jid.Server == types.HiddenUserServer {
		if pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil &&
			!pn.IsEmpty() {
			target = pn.ToNonAD()
		}
	}
	key := target.String()
	a.presenceMu.Lock()
	if time.Since(a.presenceAt[key]) < time.Minute {
		a.presenceMu.Unlock()
		return
	}
	a.presenceAt[key] = time.Now()
	a.presenceChat[key] = chat
	a.presenceChat[jid.String()] = chat
	a.presenceMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.cli.SubscribePresence(ctx, target); err != nil {
			log.Printf("presence subscribe %s: %v", chat, err)
		}
	}()
}

// onPresence forwards an online/last-seen state to the plugin for a chat the
// user asked about.
func (a *App) onPresence(evt *events.Presence) {
	if evt == nil || evt.From.IsEmpty() {
		return
	}
	chat := a.presenceChatFor(evt.From)
	if chat == "" {
		return
	}
	lastSeen := int64(0)
	if !evt.LastSeen.IsZero() {
		lastSeen = evt.LastSeen.Unix()
	}
	a.hub.broadcast(eventPresence{
		Event:       "presence",
		Chat:        chat,
		Unavailable: evt.Unavailable,
		LastSeen:    lastSeen,
	})
}

func (a *App) presenceChatFor(jid types.JID) string {
	key := jid.ToNonAD().String()
	a.presenceMu.Lock()
	chat := a.presenceChat[key]
	a.presenceMu.Unlock()
	if chat != "" {
		return chat
	}
	if jid.Server == types.HiddenUserServer && a.cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil &&
			!pn.IsEmpty() {
			a.presenceMu.Lock()
			chat = a.presenceChat[pn.ToNonAD().String()]
			a.presenceMu.Unlock()
		}
	}
	return chat
}

func (a *App) resetPresence() {
	a.presenceMu.Lock()
	a.presenceChat = make(map[string]string)
	a.presenceAt = make(map[string]time.Time)
	a.presenceMu.Unlock()
}

const presenceAutoSubscribe = 15

func (a *App) presenceAutoCount() int {
	if a.presenceAuto < 0 {
		return presenceAutoSubscribe
	}
	return a.presenceAuto
}

// subscribeRecentPresence asks for presence updates for a small set of recent
// direct chats. WhatsApp requires one subscription per contact, so this is
// deliberately bounded and paced.
func (a *App) subscribeRecentPresence() {
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() {
		return
	}
	chats, err := a.store.ListChats(200)
	if err != nil {
		return
	}
	if a.presenceAutoCount() <= 0 {
		return
	}
	count := 0
	for _, chat := range chats {
		if chat.Kind != "dm" || chat.LastTS == 0 {
			continue
		}
		select {
		case <-a.closed:
			return
		default:
		}
		a.SubscribePresence(context.Background(), chat.JID)
		count++
		if count >= a.presenceAutoCount() {
			return
		}
		select {
		case <-a.closed:
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}
