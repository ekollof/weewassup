package main

import (
	"log"
	"os"
	"strconv"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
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
	chats, paths, err := a.store.ExpireMessages(time.Now().Unix())
	if err != nil {
		log.Printf("expire messages: %v", err)
		return
	}
	for _, path := range paths {
		if path != "" {
			_ = os.Remove(path)
		}
	}
	if len(chats) == 0 {
		return
	}
	a.hub.broadcast(eventExpired{Event: "messages_expired", Chats: chats})
}
