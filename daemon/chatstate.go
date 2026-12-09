package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// deleteChat removes all local state for a chat and asks the plugin to close
// its buffer. WhatsApp emits this when a chat is deleted on another device.
func (a *App) deleteChat(jid types.JID) {
	chat := jid.String()
	if err := a.store.DeleteChat(chat); err != nil {
		log.Printf("delete chat %s: %v", chat, err)
		return
	}
	if a.stateDir != "" {
		_ = os.RemoveAll(filepath.Join(a.stateDir, "media", safeComponent(chat)))
	}
	a.hub.broadcast(eventChatDeleted{Event: "chat_deleted", Chat: chat})
}

// clearChat removes messages but keeps the chat entry, matching WhatsApp's
// "clear chat" action.
func (a *App) clearChat(jid types.JID) {
	chat := jid.String()
	if err := a.store.ClearChat(chat); err != nil {
		log.Printf("clear chat %s: %v", chat, err)
		return
	}
	a.hub.broadcast(eventChatCleared{Event: "chat_cleared", Chat: chat})
}

// ClearLocalChat removes stored messages and media while keeping the chat.
func (a *App) ClearLocalChat(ctx context.Context, chat string) error {
	jid, err := parseJID(chat)
	if err != nil {
		return err
	}
	if err := a.store.ClearChat(jid.String()); err != nil {
		return err
	}
	if a.stateDir != "" {
		_ = os.RemoveAll(filepath.Join(a.stateDir, "media",
			safeComponent(jid.String())))
	}
	a.hub.broadcast(eventChatCleared{Event: "chat_cleared", Chat: jid.String()})
	return nil
}

// JoinGroup joins a group from a chat.whatsapp.com invite link.
func (a *App) JoinGroup(ctx context.Context, link string) (string, error) {
	link = strings.TrimSpace(link)
	if link == "" {
		return "", fmt.Errorf("empty invite link")
	}
	if !strings.Contains(link, "chat.whatsapp.com/") {
		return "", fmt.Errorf("use a chat.whatsapp.com invite link")
	}
	if a.mock {
		return "", fmt.Errorf("group join is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return "", errNotPaired
	}
	jid, err := a.cli.JoinGroupWithLink(ctx, link)
	if err != nil {
		return "", err
	}
	if jid.IsEmpty() {
		return "", fmt.Errorf("WhatsApp did not return a group")
	}
	chat := jid.String()
	now := time.Now().Unix()
	name := a.chatName(chat, "")
	_ = a.store.UpsertChat(Chat{JID: chat, Name: name, Kind: "group", LastTS: now})
	a.addSystemMessage(chat, systemID(now, "joined"),
		"joined group via invite link", now)
	return chat, nil
}

// ForgetChat removes a chat from local history without touching the phone.
func (a *App) ForgetChat(ctx context.Context, chat string) error {
	jid, err := parseJID(chat)
	if err != nil {
		return err
	}
	a.deleteChat(jid)
	return nil
}

func (a *App) handleChatState(raw any) {
	switch evt := raw.(type) {
	case *events.DeleteChat:
		a.deleteChat(evt.JID)
	case *events.ClearChat:
		a.clearChat(evt.JID)
	}
}
