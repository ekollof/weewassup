package main

import (
	"context"
	"log"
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
		if msgs, err := a.store.Messages(chat, 1, 0); err == nil && len(msgs) == 0 {
			fctx, fcancel := context.WithTimeout(context.Background(), 30*time.Second)
			a.fetchNewsletter(fctx, meta.ID, name, newsletterFetchCount, false)
			fcancel()
		}
		a.subscribeNewsletter(gen, meta.ID, 0)
	}
}

func (a *App) currentNewsletterGen(gen int) bool {
	a.newsletterMu.Lock()
	defer a.newsletterMu.Unlock()
	return a.newsletterGen == gen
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
	for _, item := range items {
		if item == nil || item.Message == nil || item.MessageID == "" {
			continue
		}
		msg := item.Message
		viewOnce := isViewOnce(msg)
		text := a.messageText(msg)
		if viewOnce {
			text = viewOnceText(text)
		}
		if text == "" {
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
		if media := mediaRefFromMessage(msg); media != nil && !viewOnce {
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
			continue
		}
		inserted++
		if m.TS > lastTS {
			lastTS = m.TS
		}
		if !live {
			continue
		}
		if err := a.store.AddUnread(chat, 1); err != nil {
			log.Printf("newsletter unread %s: %v", chat, err)
		}
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
	}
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
