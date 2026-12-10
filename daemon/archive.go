package main

import (
	"context"
	"log"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// applyArchive mirrors an archive/unarchive from another device.
func (a *App) applyArchive(evt *events.Archive) {
	archived := false
	if evt.Action != nil {
		archived = evt.Action.GetArchived()
	}
	chat := evt.JID.String()
	if err := a.store.SetChatArchived(chat, archived); err != nil {
		log.Printf("archive %s: %v", chat, err)
		return
	}
	if archived {
		// WhatsApp unpins a chat when it is archived.
		_ = a.store.SetChatPinned(chat, false)
	}
	a.broadcastChat(chat)
}

// SetArchived changes the archive state through WhatsApp app state.
func (a *App) SetArchived(ctx context.Context, chat string, archived bool) error {
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if a.mock {
		if err := a.store.SetChatArchived(chat, archived); err != nil {
			return err
		}
		if archived {
			_ = a.store.SetChatPinned(chat, false)
		}
		a.broadcastChat(chat)
		return nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	var last time.Time
	var key *waCommon.MessageKey
	if anchor, err := a.store.LatestHistoryAnchor(chat); err == nil && anchor.ID != "" {
		last = time.Unix(anchor.TS, 0)
		key = &waCommon.MessageKey{
			RemoteJID: proto.String(chat),
			FromMe:    proto.Bool(anchor.FromMe),
			ID:        proto.String(anchor.ID),
		}
	}
	if err := a.cli.SendAppState(ctx,
		appstate.BuildArchive(jid, archived, last, key)); err != nil {
		return err
	}
	if err := a.store.SetChatArchived(chat, archived); err != nil {
		return err
	}
	if archived {
		_ = a.store.SetChatPinned(chat, false)
	}
	a.broadcastChat(chat)
	return nil
}
