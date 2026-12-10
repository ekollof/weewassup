package main

import (
	"context"
	"fmt"

	"go.mau.fi/whatsmeow/types"
)

// ChatInfo returns the local and, for groups, live metadata for a chat.
func (a *App) ChatInfo(ctx context.Context, chat string) (*ChatInfo, error) {
	jid, err := parseJID(chat)
	if err != nil {
		return nil, err
	}
	stored, _ := a.store.Chat(chat)
	info := &ChatInfo{
		JID:         chat,
		Name:        stored.Name,
		Kind:        stored.Kind,
		Unread:      stored.Unread,
		LastTS:      stored.LastTS,
		Muted:       stored.Muted,
		Archived:    stored.Archived,
		Pinned:      stored.Pinned,
		Description: stored.Description,
		Expires:     "off",
	}
	if stored.ExpiresIn > 0 {
		info.Expires = formatTimer(uint32(stored.ExpiresIn))
	}
	if jid.Server != types.GroupServer {
		if info.Kind == "" {
			info.Kind = kindFor(jid)
		}
		return info, nil
	}
	if a.mock {
		members := a.mockGroupMembers(chat)
		info.Members = len(members)
		for _, m := range members {
			if m.Role == "admin" || m.Role == "super" {
				info.Admins++
			}
		}
		return info, nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return info, nil
	}
	group, err := a.cli.GetGroupInfo(ctx, jid)
	if err != nil {
		return info, fmt.Errorf("group info: %w", err)
	}
	if group.Name != "" {
		info.Name = group.Name
		a.rememberGroup(chat, group.Name)
	}
	info.Members = len(group.Participants)
	for _, member := range group.Participants {
		if member.IsAdmin || member.IsSuperAdmin {
			info.Admins++
		}
	}
	info.Announce = group.IsAnnounce
	info.Locked = group.IsLocked
	if group.Topic != "" {
		info.Description = group.Topic
		_ = a.store.SetChatDescription(chat, group.Topic)
	}
	seconds := int64(0)
	if group.IsEphemeral {
		seconds = int64(group.DisappearingTimer)
	}
	a.applyChatExpiration(chat, seconds)
	if seconds > 0 {
		info.Expires = formatTimer(uint32(seconds))
	} else {
		info.Expires = "off"
	}
	return info, nil
}
