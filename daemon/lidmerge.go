package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// mergeLIDChats folds @lid chats into their phone-number chat when both
// exist: WhatsApp migrated many contacts to LID addressing, which would
// otherwise split one conversation across two buffers. Called from
// refreshChatNames (connect, contact sync, /cwassup names).
func (a *App) mergeLIDChats() {
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() {
		return
	}
	chats, err := a.store.ListChats(2000)
	if err != nil {
		return
	}
	for _, c := range chats {
		if c.Kind != "dm" || !strings.HasSuffix(c.JID, "@lid") {
			continue
		}
		lid, err := parseJID(c.JID)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, lid)
		cancel()
		if err != nil || pn.IsEmpty() {
			continue
		}
		target := pn.ToNonAD().String()
		if target == c.JID {
			continue
		}
		existing, err := a.store.Chat(target)
		if err != nil || existing.JID != target {
			continue
		}
		if err := a.mergeChatPair(c.JID, target); err != nil {
			log.Printf("merge chat %s into %s: %v", c.JID, target, err)
		}
	}
}

// mergeChatPair moves messages, reactions and media files from one chat
// into another, drops the source chat, and notifies the plugin.
func (a *App) mergeChatPair(from, to string) error {
	type movedFile struct{ oldPath, newPath string }
	movedFiles := make(map[string]movedFile)
	if a.stateDir != "" {
		msgs, err := a.store.AllMessages(from)
		if err == nil {
			dstDir := filepath.Join(a.stateDir, "media", safeComponent(to))
			for _, m := range msgs {
				if m.MediaPath == "" || m.ID == "" {
					continue
				}
				if err := os.MkdirAll(dstDir, 0o700); err != nil {
					continue
				}
				dst := filepath.Join(dstDir, filepath.Base(m.MediaPath))
				if dst == m.MediaPath {
					movedFiles[m.ID] = movedFile{m.MediaPath, dst}
					continue
				}
				if _, serr := os.Stat(dst); serr == nil {
					continue
				}
				if err := os.Rename(m.MediaPath, dst); err == nil {
					movedFiles[m.ID] = movedFile{m.MediaPath, dst}
				}
			}
		}
	}
	n, err := a.store.MergeChatMessages(from, to)
	if err != nil {
		return err
	}
	for id, f := range movedFiles {
		_ = a.store.UpdateMessageMediaPath(to, id, f.oldPath, f.newPath)
	}
	if a.stateDir != "" {
		_ = os.RemoveAll(filepath.Join(a.stateDir, "media", safeComponent(from)))
	}
	log.Printf("merged chat %s into %s (%d messages)", from, to, n)
	if a.hub != nil {
		a.hub.broadcast(eventChatDeleted{Event: "chat_deleted", Chat: from})
		a.broadcastChat(to)
	}
	return nil
}
