package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

const maxGroupNameRunes = 25

// parseParticipant accepts a bare phone number or a user/LID JID.
func parseParticipant(raw string) (types.JID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return types.EmptyJID, fmt.Errorf("empty participant")
	}
	if !strings.Contains(raw, "@") {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, raw)
		if digits == "" {
			return types.EmptyJID, fmt.Errorf("invalid phone number %q", raw)
		}
		return types.NewJID(digits, types.DefaultUserServer), nil
	}
	jid, err := types.ParseJID(raw)
	if err != nil {
		return types.EmptyJID, fmt.Errorf("invalid JID %q: %w", raw, err)
	}
	if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer {
		return types.EmptyJID, fmt.Errorf("%s is not a user JID", raw)
	}
	return jid.ToNonAD(), nil
}

func (a *App) parseParticipants(raw []string) ([]types.JID, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("no participants supplied")
	}
	out := make([]types.JID, 0, len(raw))
	for _, value := range raw {
		jid, err := parseParticipant(value)
		if err != nil {
			return nil, err
		}
		out = append(out, jid)
	}
	return out, nil
}

// CreateGroup creates a WhatsApp group and seeds it with a system line so it
// gets a buffer even before someone posts.
func (a *App) CreateGroup(ctx context.Context, name string, rawParticipants []string) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", fmt.Errorf("empty group name")
	}
	if utf8.RuneCountInString(name) > maxGroupNameRunes {
		return "", "", fmt.Errorf("group name is limited to %d characters", maxGroupNameRunes)
	}
	participants, err := a.parseParticipants(rawParticipants)
	if err != nil {
		return "", "", err
	}
	if a.mock {
		return "", "", fmt.Errorf("group management is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return "", "", errNotPaired
	}
	info, err := a.cli.CreateGroup(ctx, whatsmeow.ReqCreateGroup{
		Name:         name,
		Participants: participants,
	})
	if err != nil {
		return "", "", err
	}
	chat := info.JID.String()
	now := time.Now().Unix()
	if err := a.store.UpsertChat(Chat{JID: chat, Name: name, Kind: "group", LastTS: now}); err != nil {
		return "", "", err
	}
	a.rememberGroup(chat, name)
	a.addSystemMessage(chat, fmt.Sprintf("sys-%d-create", now), "group created", now)
	return chat, name, nil
}

// UpdateGroup adds, removes, promotes or demotes members.
func (a *App) UpdateGroup(ctx context.Context, chat, action string, rawParticipants []string) (int, error) {
	jid, err := parseJID(chat)
	if err != nil {
		return 0, err
	}
	if jid.Server != types.GroupServer {
		return 0, fmt.Errorf("%s is not a group", chat)
	}
	participants, err := a.parseParticipants(rawParticipants)
	if err != nil {
		return 0, err
	}
	var change whatsmeow.ParticipantChange
	switch action {
	case "add":
		change = whatsmeow.ParticipantChangeAdd
	case "remove":
		change = whatsmeow.ParticipantChangeRemove
	case "promote":
		change = whatsmeow.ParticipantChangePromote
	case "demote":
		change = whatsmeow.ParticipantChangeDemote
	default:
		return 0, fmt.Errorf("unknown group action %q", action)
	}
	if a.mock {
		return 0, fmt.Errorf("group management is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return 0, errNotPaired
	}
	if change != whatsmeow.ParticipantChangeAdd {
		participants = a.resolveGroupParticipants(ctx, jid, participants)
	}
	result, err := a.cli.UpdateGroupParticipants(ctx, jid, participants, change)
	if err != nil {
		return 0, err
	}
	updated := 0
	var failed []string
	for _, participant := range result {
		if participant.Error != 0 {
			failed = append(failed, fmt.Sprintf("%s (error %d)",
				participant.JID, participant.Error))
			continue
		}
		updated++
	}
	if len(failed) > 0 {
		return updated, fmt.Errorf("failed for %s", strings.Join(failed, ", "))
	}
	if updated == 0 {
		updated = len(participants)
	}
	return updated, nil
}

// resolveGroupParticipants maps phone/LID inputs to the JID the group
// actually uses for that member.
func (a *App) resolveGroupParticipants(ctx context.Context, group types.JID, participants []types.JID) []types.JID {
	info, err := a.cli.GetGroupInfo(ctx, group)
	if err != nil {
		return participants
	}
	return matchGroupParticipants(info.Participants, participants)
}

func matchGroupParticipants(members []types.GroupParticipant, participants []types.JID) []types.JID {
	out := make([]types.JID, 0, len(participants))
	for _, want := range participants {
		matched := want
		for _, member := range members {
			if member.JID.ToNonAD() == want ||
				member.PhoneNumber.ToNonAD() == want ||
				member.LID.ToNonAD() == want {
				matched = member.JID
				break
			}
		}
		out = append(out, matched)
	}
	return out
}

// GroupMembers returns the participant list with display names and roles.
func (a *App) GroupMembers(ctx context.Context, chat string) ([]Member, error) {
	jid, err := parseJID(chat)
	if err != nil {
		return nil, err
	}
	if jid.Server != types.GroupServer {
		return nil, fmt.Errorf("%s is not a group", chat)
	}
	if a.mock {
		return a.mockGroupMembers(chat), nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return nil, errNotPaired
	}
	info, err := a.cli.GetGroupInfo(ctx, jid)
	if err != nil {
		return nil, err
	}
	self, _ := parseJID(a.selfJID())
	members := make([]Member, 0, len(info.Participants))
	for _, participant := range info.Participants {
		name := participant.DisplayName
		if name == "" {
			name = a.displayName(participant.JID, "")
		}
		if (name == "" || name == participant.JID.User) &&
			!participant.PhoneNumber.IsEmpty() {
			name = a.displayName(participant.PhoneNumber, "")
		}
		if name == "" {
			name = participant.JID.User
		}
		role := "member"
		if participant.IsSuperAdmin {
			role = "super"
		} else if participant.IsAdmin {
			role = "admin"
		}
		me := !self.IsEmpty() &&
			(participant.JID.ToNonAD() == self ||
				participant.PhoneNumber.ToNonAD() == self)
		members = append(members, Member{
			JID:  participant.JID.String(),
			Name: name,
			Role: role,
			Me:   me,
		})
	}
	sort.SliceStable(members, func(i, j int) bool {
		ri, rj := memberRank(members[i].Role), memberRank(members[j].Role)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(members[i].Name) <
			strings.ToLower(members[j].Name)
	})
	return members, nil
}

func memberRank(role string) int {
	switch role {
	case "super":
		return 0
	case "admin":
		return 1
	default:
		return 2
	}
}

func (a *App) mockGroupMembers(chat string) []Member {
	msgs, _ := a.store.Messages(chat, 100, 0)
	seen := make(map[string]bool)
	var members []Member
	for _, m := range msgs {
		if m.Sender == "" || m.Sender == chat || seen[m.Sender] {
			continue
		}
		seen[m.Sender] = true
		name := m.SenderName
		if name == "" {
			name = m.Sender
		}
		members = append(members, Member{
			JID: m.Sender, Name: name, Role: "member",
		})
	}
	if len(members) == 0 {
		members = append(members, Member{
			JID: "mock@s.whatsapp.net", Name: "me", Role: "admin", Me: true,
		})
	}
	return members
}

// GroupInviteLink returns the current group invite link, optionally resetting
// (revoking) the old one.
func (a *App) GroupInviteLink(ctx context.Context, chat string, reset bool) (string, error) {
	jid, err := parseJID(chat)
	if err != nil {
		return "", err
	}
	if jid.Server != types.GroupServer {
		return "", fmt.Errorf("%s is not a group", chat)
	}
	if a.mock {
		return "", fmt.Errorf("group invites are not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return "", errNotPaired
	}
	return a.cli.GetGroupInviteLink(ctx, jid, reset)
}

func (a *App) LeaveGroup(ctx context.Context, chat string) error {
	jid, err := parseJID(chat)
	if err != nil {
		return err
	}
	if jid.Server != types.GroupServer {
		return fmt.Errorf("%s is not a group", chat)
	}
	if a.mock {
		return fmt.Errorf("group management is not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	if err := a.cli.LeaveGroup(ctx, jid); err != nil {
		return err
	}
	now := time.Now().Unix()
	a.addSystemMessage(chat, fmt.Sprintf("sys-%d-leave", now), "you left the group", now)
	return nil
}
