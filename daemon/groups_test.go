package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestParseParticipant(t *testing.T) {
	cases := []struct {
		in   string
		want string
		bad  bool
	}{
		{"+31 6 1234 5678", "31612345678@s.whatsapp.net", false},
		{"31612345678", "31612345678@s.whatsapp.net", false},
		{"123456789012345@lid", "123456789012345@lid", false},
		{"123:4@s.whatsapp.net", "123@s.whatsapp.net", false},
		{"", "", true},
		{"abc", "", true},
		{"123@g.us", "", true},
		{"123@newsletter", "", true},
	}
	for _, tc := range cases {
		jid, err := parseParticipant(tc.in)
		if tc.bad {
			if err == nil {
				t.Fatalf("parseParticipant(%q) = %s, want error", tc.in, jid)
			}
			continue
		}
		if err != nil || jid.String() != tc.want {
			t.Fatalf("parseParticipant(%q) = %s, %v; want %s", tc.in, jid, err, tc.want)
		}
	}
}

func TestCreateGroupValidation(t *testing.T) {
	a := &App{mock: true}
	ctx := context.Background()
	if _, _, err := a.CreateGroup(ctx, "", []string{"31612345678"}); err == nil {
		t.Fatal("empty group name accepted")
	}
	if _, _, err := a.CreateGroup(ctx, strings.Repeat("x", 26),
		[]string{"31612345678"}); err == nil {
		t.Fatal("overlong group name accepted")
	}
	if _, _, err := a.CreateGroup(ctx, "Family", nil); err == nil {
		t.Fatal("group without participants accepted")
	}
	if _, _, err := a.CreateGroup(ctx, "Family",
		[]string{"31612345678"}); err == nil {
		t.Fatal("mock group creation unexpectedly succeeded")
	}
}

func TestMockGroupMembers(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	group := "120363000000000001@g.us"
	for _, m := range []Message{
		{Chat: group, ID: "1", Sender: "1@s.whatsapp.net", SenderName: "Alice", Text: "hi", IsGroup: true},
		{Chat: group, ID: "2", Sender: "2@s.whatsapp.net", SenderName: "Bob", Text: "yo", IsGroup: true},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s}
	members, err := a.GroupMembers(context.Background(), group)
	if err != nil || len(members) != 2 {
		t.Fatalf("GroupMembers() = %+v, %v", members, err)
	}
	if members[0].Name != "Alice" || members[1].Name != "Bob" {
		t.Fatalf("members = %+v", members)
	}
	if _, err := a.GroupMembers(context.Background(), "123@s.whatsapp.net"); err == nil {
		t.Fatal("direct chat accepted as a group")
	}
}

func TestChatInfo(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	group := "120363000000000001@g.us"
	for _, m := range []Message{
		{Chat: group, ID: "1", Sender: "1@s.whatsapp.net", SenderName: "Alice", Text: "hi", IsGroup: true},
		{Chat: group, ID: "2", Sender: "2@s.whatsapp.net", SenderName: "Bob", Text: "yo", IsGroup: true},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s}
	info, err := a.ChatInfo(context.Background(), group)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != "group" || info.Members != 2 || info.Expires != "off" {
		t.Fatalf("ChatInfo() = %+v", info)
	}
}

func TestJoinGroupValidation(t *testing.T) {
	a := &App{mock: true}
	ctx := context.Background()
	if _, err := a.JoinGroup(ctx, ""); err == nil {
		t.Fatal("empty join link accepted")
	}
	if _, err := a.JoinGroup(ctx, "https://example.com/group"); err == nil {
		t.Fatal("non-WhatsApp link accepted")
	}
	if _, err := a.JoinGroup(ctx,
		"https://chat.whatsapp.com/abc123"); err == nil {
		t.Fatal("mock group join unexpectedly succeeded")
	}
}

func TestGroupInviteLinkRejectsNonGroup(t *testing.T) {
	a := &App{mock: true}
	if _, err := a.GroupInviteLink(context.Background(),
		"a@s.whatsapp.net", false); err == nil {
		t.Fatal("direct chat accepted as a group")
	}
	if _, err := a.GroupInviteLink(context.Background(),
		"12345-67890@g.us", false); err == nil {
		t.Fatal("mock group invite unexpectedly succeeded")
	}
}

func TestUpdateGroupRejectsNonGroup(t *testing.T) {
	a := &App{}
	if _, err := a.UpdateGroup(context.Background(), "123@s.whatsapp.net",
		"add", []string{"456"}); err == nil {
		t.Fatal("direct chat accepted as a group")
	}
	if _, err := a.UpdateGroup(context.Background(),
		"123@g.us", "rename", []string{"456"}); err == nil {
		t.Fatal("unknown action accepted")
	}
}

func TestGroupParticipantMatching(t *testing.T) {
	lid := types.NewJID("111", types.HiddenUserServer)
	pn := types.NewJID("222", types.DefaultUserServer)
	members := []types.GroupParticipant{{JID: lid, PhoneNumber: pn}}
	got := matchGroupParticipants(members, []types.JID{pn})
	if len(got) != 1 || got[0] != lid {
		t.Fatalf("phone match = %v, want %s", got, lid)
	}
	got = matchGroupParticipants(members,
		[]types.JID{types.NewJID("333", types.DefaultUserServer)})
	if len(got) != 1 || got[0].User != "333" {
		t.Fatalf("unmatched participant = %v", got)
	}
}
