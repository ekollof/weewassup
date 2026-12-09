package main

import (
	"context"
	"log"
	"time"

	"go.mau.fi/whatsmeow/appstate"
)

// syncChatState applies app-state changes missed while the daemon was offline.
// Mute, archive and chat deletion live in regular_high/regular_low.
func (a *App) syncChatState() {
	if a.cli == nil || a.mock {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a.fetchChatState(ctx, false)
}

// SyncChatState forces a full replay of chat app state. This repairs state
// deleted or changed before the daemon handled the relevant events.
func (a *App) SyncChatState() error {
	if a.mock {
		return nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return a.fetchChatState(ctx, true)
}

func (a *App) fetchChatState(ctx context.Context, full bool) error {
	var firstErr error
	for _, name := range []appstate.WAPatchName{
		appstate.WAPatchRegularHigh,
		appstate.WAPatchRegularLow,
	} {
		if err := a.cli.FetchAppState(ctx, name, full, false); err != nil {
			log.Printf("chat app-state sync %s (full=%v): %v", name, full, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// syncGroups refreshes group names and disappearing-message timers on every
// connect. It never creates buffers or chats.
func (a *App) syncGroups() {
	if a.cli == nil || a.mock || !a.cli.IsLoggedIn() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	groups, err := a.cli.GetJoinedGroups(ctx)
	if err != nil {
		log.Printf("group state sync: %v", err)
		return
	}
	for _, group := range groups {
		if group == nil || group.JID.IsEmpty() {
			continue
		}
		chat := group.JID.String()
		if group.Name != "" {
			a.rememberGroup(chat, group.Name)
		}
		seconds := int64(0)
		if group.IsEphemeral {
			seconds = int64(group.DisappearingTimer)
		}
		a.applyChatExpiration(chat, seconds)
	}
	log.Printf("group state sync: %d groups", len(groups))
}
