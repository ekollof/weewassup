package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// messageExpiration returns the disappearing-message timer in seconds for a
// message, or 0 when it does not expire.
func messageExpiration(msg *waE2E.Message) int64 {
	ci := messageContext(msg)
	if ci == nil {
		return 0
	}
	return int64(ci.GetExpiration())
}

func expiresAt(ts, seconds int64) int64 {
	if seconds <= 0 {
		return 0
	}
	return ts + seconds
}

// attachExpiration adds the disappearing-message timer to a media message.
func attachExpiration(msg *waE2E.Message, seconds int64) {
	if msg == nil || seconds <= 0 {
		return
	}
	ci := &waE2E.ContextInfo{Expiration: proto.Uint32(uint32(seconds))}
	switch {
	case msg.GetImageMessage() != nil:
		msg.ImageMessage.ContextInfo = ci
	case msg.GetVideoMessage() != nil:
		msg.VideoMessage.ContextInfo = ci
	case msg.GetAudioMessage() != nil:
		msg.AudioMessage.ContextInfo = ci
	case msg.GetDocumentMessage() != nil:
		msg.DocumentMessage.ContextInfo = ci
	case msg.GetStickerMessage() != nil:
		msg.StickerMessage.ContextInfo = ci
	}
}

// attachForwardContext marks a message as forwarded and applies the target
// chat's disappearing timer.
func attachForwardContext(msg *waE2E.Message, seconds int64) {
	if msg == nil {
		return
	}
	ci := &waE2E.ContextInfo{
		IsForwarded:     proto.Bool(true),
		ForwardingScore: proto.Uint32(1),
	}
	if seconds > 0 {
		ci.Expiration = proto.Uint32(uint32(seconds))
	}
	switch {
	case msg.GetExtendedTextMessage() != nil:
		msg.ExtendedTextMessage.ContextInfo = ci
	case msg.GetImageMessage() != nil:
		msg.ImageMessage.ContextInfo = ci
	case msg.GetVideoMessage() != nil:
		msg.VideoMessage.ContextInfo = ci
	case msg.GetAudioMessage() != nil:
		msg.AudioMessage.ContextInfo = ci
	case msg.GetDocumentMessage() != nil:
		msg.DocumentMessage.ContextInfo = ci
	case msg.GetStickerMessage() != nil:
		msg.StickerMessage.ContextInfo = ci
	}
}

func (a *App) applyChatExpiration(chat string, seconds int64) {
	if seconds < 0 {
		seconds = 0
	}
	if err := a.store.SetChatExpiration(chat, seconds); err != nil {
		log.Printf("chat expiration %s: %v", chat, err)
	}
}

func (a *App) chatExpiration(chat string) int64 {
	return a.store.ChatExpiration(chat)
}

// SetExpiration changes the disappearing-message timer for a chat.
func (a *App) SetExpiration(ctx context.Context, chat, value string) (int64, string, error) {
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return 0, "", err
	}
	if jid.Server == types.NewsletterServer {
		return 0, "", fmt.Errorf("WhatsApp channels are read-only")
	}
	value = strings.TrimSpace(value)
	timer, ok := whatsmeow.ParseDisappearingTimerString(value)
	if !ok {
		return 0, "", fmt.Errorf("use off, 24h, 7d or 90d")
	}
	seconds := int64(timer.Seconds())
	label := "off"
	if seconds > 0 {
		label = formatTimer(uint32(seconds))
	}
	if a.mock {
		a.applyChatExpiration(chat, seconds)
		return seconds, label, nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return 0, "", errNotPaired
	}
	if err := a.cli.SetDisappearingTimer(ctx, jid, timer, time.Now()); err != nil {
		return 0, "", err
	}
	a.applyChatExpiration(chat, seconds)
	return seconds, label, nil
}

// applyEphemeralSetting records a DM disappearing-timer change and prints the
// same kind of system line WhatsApp shows.
func (a *App) applyEphemeralSetting(chat string, seconds int64) {
	a.applyChatExpiration(chat, seconds)
	now := time.Now().Unix()
	text := "disappearing messages turned off"
	if seconds > 0 {
		text = "disappearing messages set to " +
			formatTimer(uint32(seconds))
	}
	a.addSystemMessage(chat, systemID(now, "expiration"), text, now)
}

func systemID(ts int64, kind string) string {
	return "sys-" + strconv.FormatInt(ts, 10) + "-" + kind
}

// runExpiryLoop removes messages whose disappearing timer elapsed and tells
// the plugin to reload affected buffers.
func (a *App) runExpiryLoop() {
	a.expireMessages()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.closed:
			return
		case <-ticker.C:
			a.expireMessages()
		}
	}
}

func (a *App) expireMessages() {
	now := time.Now().Unix()
	chats, paths, err := a.store.ExpireMessages(now)
	if err != nil {
		log.Printf("expire messages: %v", err)
	}
	for _, path := range paths {
		if path != "" {
			_ = os.Remove(path)
		}
	}
	if len(chats) > 0 {
		a.hub.broadcast(eventExpired{Event: "messages_expired", Chats: chats})
	}
	if unmuted, err := a.store.ExpiredMutes(now); err == nil {
		for _, jid := range unmuted {
			a.broadcastChat(jid)
		}
	}
	a.pruneMedia(now)
}

// pruneMedia enforces the configured downloaded-media retention limits.
func (a *App) pruneMedia(now int64) {
	if a.mediaMaxAgeDays <= 0 && a.mediaMaxSizeMiB <= 0 {
		return
	}
	paths, err := a.store.PruneMedia(a.mediaMaxAgeDays, a.mediaMaxSizeMiB, now)
	if err != nil {
		log.Printf("prune media: %v", err)
		return
	}
	for _, path := range paths {
		if path != "" {
			_ = os.Remove(path)
		}
	}
	if len(paths) > 0 {
		log.Printf("pruned %d downloaded media file(s)", len(paths))
	}
}
