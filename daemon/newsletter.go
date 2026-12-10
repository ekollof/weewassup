package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const newsletterFetchCount = 20

// syncNewsletters registers followed channels, fills channels without local
// history, and keeps live-update subscriptions alive for this connection.
func (a *App) syncNewsletters() {
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() {
		return
	}
	a.newsletterMu.Lock()
	a.newsletterGen++
	gen := a.newsletterGen
	a.newsletterMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := a.cli.GetSubscribedNewsletters(ctx)
	if err != nil {
		log.Printf("newsletter list: %v", err)
		return
	}
	for _, meta := range list {
		if meta == nil || meta.ID.IsEmpty() || !a.currentNewsletterGen(gen) {
			continue
		}
		chat := meta.ID.String()
		name := meta.ThreadMeta.Name.Text
		if name == "" {
			name = a.chatName(chat, "")
		}
		if err := a.store.UpsertChat(Chat{JID: chat, Name: name, Kind: "channel"}); err != nil {
			log.Printf("newsletter chat %s: %v", chat, err)
			continue
		}
		a.hub.broadcast(eventChat{Event: "chat", Chat: Chat{JID: chat, Name: name, Kind: "channel"}})
		// Subscribe before fetching: some channels only answer the
		// messages query once a live-update subscription is active.
		a.subscribeNewsletterSync(ctx, gen, meta.ID)
		if msgs, err := a.store.Messages(chat, 1, 0); err == nil && len(msgs) == 0 {
			fctx, fcancel := context.WithTimeout(context.Background(), 30*time.Second)
			a.fetchNewsletter(fctx, meta.ID, name, newsletterFetchCount, false)
			fcancel()
		}
	}
}

// newsletterTarget classifies user input for follow/unfollow: a channel
// invite link, a bare invite code, or a @newsletter JID.
func newsletterTarget(input string) (jid types.JID, invite string, err error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return types.EmptyJID, "", fmt.Errorf("empty channel link or JID")
	}
	if strings.Contains(input, "@newsletter") {
		parsed, perr := parseJID(input)
		if perr != nil {
			return types.EmptyJID, "", perr
		}
		if parsed.Server != types.NewsletterServer {
			return types.EmptyJID, "", fmt.Errorf("%s is not a channel JID", input)
		}
		return parsed, "", nil
	}
	code := input
	if i := strings.Index(code, "whatsapp.com/channel/"); i >= 0 {
		code = code[i+len("whatsapp.com/channel/"):]
	} else if strings.Contains(input, "/") || strings.Contains(input, ".") {
		return types.EmptyJID, "", fmt.Errorf("use a whatsapp.com/channel/ link, invite code or @newsletter JID")
	}
	// Strip any query/fragment/path tail from the invite code.
	if i := strings.IndexAny(code, "/?#"); i >= 0 {
		code = code[:i]
	}
	if code == "" {
		return types.EmptyJID, "", fmt.Errorf("empty channel invite code")
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' || r == '-' || r == '_') {
			return types.EmptyJID, "", fmt.Errorf("invalid channel invite code %q", input)
		}
	}
	return types.EmptyJID, code, nil
}

func (a *App) resolveNewsletter(ctx context.Context, input string) (*types.NewsletterMetadata, error) {
	jid, invite, err := newsletterTarget(input)
	if err != nil {
		return nil, err
	}
	if a.mock {
		return nil, fmt.Errorf("channel follow is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return nil, errNotPaired
	}
	var meta *types.NewsletterMetadata
	if invite != "" {
		meta, err = a.cli.GetNewsletterInfoWithInvite(ctx, invite)
	} else {
		meta, err = a.cli.GetNewsletterInfo(ctx, jid)
	}
	if err != nil {
		return nil, err
	}
	if meta == nil || meta.ID.IsEmpty() {
		return nil, fmt.Errorf("channel not found")
	}
	return meta, nil
}

func (a *App) currentNewsletterGeneration() int {
	a.newsletterMu.Lock()
	defer a.newsletterMu.Unlock()
	return a.newsletterGen
}

// FollowNewsletter follows (joins) a channel from an invite link, invite
// code or @newsletter JID, then seeds local history and live updates.
func (a *App) FollowNewsletter(ctx context.Context, input string) (string, string, error) {
	meta, err := a.resolveNewsletter(ctx, input)
	if err != nil {
		return "", "", err
	}
	if err := a.cli.FollowNewsletter(ctx, meta.ID); err != nil {
		return "", "", err
	}
	chat := meta.ID.String()
	name := meta.ThreadMeta.Name.Text
	if name == "" {
		name = a.chatName(chat, "")
	}
	if err := a.store.UpsertChat(Chat{JID: chat, Name: name, Kind: "channel"}); err != nil {
		return chat, name, err
	}
	a.hub.broadcast(eventChat{Event: "chat", Chat: Chat{JID: chat, Name: name, Kind: "channel"}})
	a.subscribeNewsletterSync(ctx, a.currentNewsletterGeneration(), meta.ID)
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	a.fetchNewsletter(fctx, meta.ID, name, newsletterFetchCount, false)
	cancel()
	return chat, name, nil
}

// UnfollowNewsletter leaves a channel identified by the current chat JID
// and/or an invite link/code/JID argument, and drops its local chat.
func (a *App) UnfollowNewsletter(ctx context.Context, chat, input string) (string, string, error) {
	var jid types.JID
	if chat != "" {
		if parsed, err := parseJID(chat); err == nil &&
			parsed.Server == types.NewsletterServer {
			jid = parsed
		}
	}
	name := ""
	if jid.IsEmpty() {
		meta, err := a.resolveNewsletter(ctx, input)
		if err != nil {
			return "", "", err
		}
		jid = meta.ID
		name = meta.ThreadMeta.Name.Text
	}
	if a.mock {
		return "", "", fmt.Errorf("channel follow is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return "", "", errNotPaired
	}
	if err := a.cli.UnfollowNewsletter(ctx, jid); err != nil {
		return "", "", err
	}
	target := jid.String()
	if name == "" {
		name = a.chatName(target, "")
	}
	a.deleteChat(jid)
	return target, name, nil
}

func (a *App) currentNewsletterGen(gen int) bool {
	a.newsletterMu.Lock()
	defer a.newsletterMu.Unlock()
	return a.newsletterGen == gen
}

// subscribeNewsletterSync subscribes to live updates inline and schedules
// the renewal; used before a first fetch so the subscription is already
// active when the messages query runs.
func (a *App) subscribeNewsletterSync(ctx context.Context, gen int, jid types.JID) {
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() || !a.currentNewsletterGen(gen) {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	duration, err := a.cli.NewsletterSubscribeLiveUpdates(sctx, jid)
	if err != nil {
		log.Printf("newsletter live updates %s: %v", jid, err)
		return
	}
	if duration > time.Minute {
		duration -= 30 * time.Second
	}
	if duration > 0 && a.currentNewsletterGen(gen) {
		a.subscribeNewsletter(gen, jid, duration)
	}
}

// subscribeNewsletter asks WhatsApp for live channel updates and renews the
// subscription before it expires. The generation guard stops old timers after
// a reconnect.
func (a *App) subscribeNewsletter(gen int, jid types.JID, delay time.Duration) {
	if delay > 0 {
		time.AfterFunc(delay, func() { a.subscribeNewsletter(gen, jid, 0) })
		return
	}
	go func() {
		if !a.currentNewsletterGen(gen) || a.cli == nil || !a.cli.IsLoggedIn() {
			return
		}
		select {
		case <-a.closed:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		duration, err := a.cli.NewsletterSubscribeLiveUpdates(ctx, jid)
		if err != nil {
			log.Printf("newsletter live updates %s: %v", jid, err)
			return
		}
		if duration > time.Minute {
			duration -= 30 * time.Second
		}
		if duration > 0 && a.currentNewsletterGen(gen) {
			a.subscribeNewsletter(gen, jid, duration)
		}
	}()
}

// handleNewsletterUpdate coalesces rapid view/reaction notifications into one
// message fetch per channel.
func (a *App) handleNewsletterUpdate(evt *events.NewsletterLiveUpdate) {
	if evt == nil || evt.JID.Server != types.NewsletterServer {
		return
	}
	chat := evt.JID.String()
	if _, err := a.store.Chat(chat); err != nil {
		return
	}
	a.newsletterMu.Lock()
	if a.newsletterQueued[chat] {
		a.newsletterMu.Unlock()
		return
	}
	a.newsletterQueued[chat] = true
	a.newsletterMu.Unlock()

	var inline []*types.NewsletterMessage
	for _, msg := range evt.Messages {
		if msg != nil && msg.Message != nil {
			inline = append(inline, msg)
		}
	}
	if len(inline) > 0 {
		a.ingestNewsletter(evt.JID, a.chatName(chat, ""), inline, true)
	}
	time.AfterFunc(2*time.Second, func() {
		a.newsletterMu.Lock()
		delete(a.newsletterQueued, chat)
		a.newsletterMu.Unlock()
		select {
		case <-a.closed:
			return
		default:
		}
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		a.fetchNewsletter(ctx, evt.JID, a.chatName(chat, ""), newsletterFetchCount, true)
	})
}

func (a *App) fetchNewsletter(ctx context.Context, jid types.JID, name string, count int, live bool) {
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return
	}
	if count <= 0 || count > 200 {
		count = newsletterFetchCount
	}
	items, err := a.cli.GetNewsletterMessages(ctx, jid, &whatsmeow.GetNewsletterMessagesParams{
		Count: count,
	})
	if err != nil {
		log.Printf("newsletter fetch %s: %v", jid, err)
		return
	}
	a.ingestNewsletter(jid, name, items, live)
}

func (a *App) ingestNewsletter(jid types.JID, name string, items []*types.NewsletterMessage, live bool) {
	chat := jid.String()
	if name == "" {
		name = a.chatName(chat, "")
	}
	inserted := 0
	var lastTS int64
	var skippedNil, skippedID, skippedText int
	for _, item := range items {
		if item == nil || item.Message == nil {
			skippedNil++
			continue
		}
		if item.MessageID == "" {
			skippedID++
			continue
		}
		msg := item.Message
		viewOnce := isViewOnce(msg)
		text := a.messageText(msg)
		if viewOnce {
			text = viewOnceText(text)
		}
		if text == "" {
			skippedText++
			continue
		}
		ts := item.Timestamp
		if ts.IsZero() {
			ts = time.Now()
		}
		m := Message{
			Chat:       chat,
			ChatName:   name,
			ID:         string(item.MessageID),
			Sender:     chat,
			SenderName: name,
			TS:         ts.Unix(),
			Text:       text,
			Raw:        marshalRaw(msg),
		}
		if viewOnce {
			m.Raw = nil
		}
		var media *mediaRef
		if !viewOnce {
			media = mediaRefFromMessage(msg)
		}
		if media != nil {
			m.MediaKind = media.Kind
			m.MediaMIME = media.MIME
			m.MediaName = media.Name
			m.MediaSize = int64(media.Size)
		}
		ok, err := a.store.InsertMessage(m)
		if err != nil {
			log.Printf("newsletter message %s/%s: %v", chat, m.ID, err)
			continue
		}
		if !ok {
			// Already stored (e.g. metadata-only from an earlier fetch
			// before downloads were queued): still fetch the file so
			// previews have something to show. The resync downloader
			// broadcasts a media event only, no duplicate message line.
			if media != nil {
				a.downloadResyncMedia([]mediaDownloadJob{
					{chat: chat, id: m.ID, ref: media},
				})
			}
			continue
		}
		inserted++
		if m.TS > lastTS {
			lastTS = m.TS
		}
		if !live {
			if media != nil {
				a.downloadResyncMedia([]mediaDownloadJob{
					{chat: chat, id: m.ID, ref: media},
				})
			}
			continue
		}
		if err := a.store.AddUnread(chat, 1); err != nil {
			log.Printf("newsletter unread %s: %v", chat, err)
		}
		if media != nil && a.queueDownload(m, media) {
			// Inline image download broadcasts the message event itself
			// once the file lands (mirrors onMessage).
			continue
		}
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
	}
	log.Printf("newsletter %s: %d items, %d inserted, %d no-message, %d no-id, %d no-text (live=%v)",
		chat, len(items), inserted, skippedNil, skippedID, skippedText, live)
	if inserted == 0 {
		return
	}
	c := Chat{JID: chat, Name: name, Kind: "channel", LastTS: lastTS}
	if err := a.store.UpsertChat(c); err != nil {
		log.Printf("newsletter chat %s: %v", chat, err)
		return
	}
	a.hub.broadcast(eventChat{Event: "chat", Chat: c})
}
