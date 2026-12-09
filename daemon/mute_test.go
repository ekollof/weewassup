package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestParseMuteDuration(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		bad  bool
	}{
		{"", 8 * time.Hour, false},
		{"8h", 8 * time.Hour, false},
		{"1d", 24 * time.Hour, false},
		{"2w", 14 * 24 * time.Hour, false},
		{"forever", 0, false},
		{"30m", 30 * time.Minute, false},
		{"0", 0, true},
		{"nope", 0, true},
	}
	for _, tc := range cases {
		got, ok := parseMuteDuration(tc.in)
		if tc.bad {
			if ok {
				t.Fatalf("parseMuteDuration(%q) accepted", tc.in)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Fatalf("parseMuteDuration(%q) = %v, %v; want %v",
				tc.in, got, ok, tc.want)
		}
	}
}

func TestSetMuted(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "123@s.whatsapp.net", Name: "Chat", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	ctx := context.Background()
	if label, err := a.SetMuted(ctx, "123@s.whatsapp.net", true, "1d"); err != nil || label != "1d" {
		t.Fatalf("SetMuted(1d) = %q, %v", label, err)
	}
	chat, err := s.Chat("123@s.whatsapp.net")
	if err != nil || !chat.Muted {
		t.Fatalf("chat not muted: %+v, %v", chat, err)
	}
	if label, err := a.SetMuted(ctx, "123@s.whatsapp.net", false, ""); err != nil || label != "off" {
		t.Fatalf("SetMuted(off) = %q, %v", label, err)
	}
	chat, err = s.Chat("123@s.whatsapp.net")
	if err != nil || chat.Muted {
		t.Fatalf("chat still muted: %+v, %v", chat, err)
	}
}

func TestSetArchived(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "123@s.whatsapp.net", Name: "Chat", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	ctx := context.Background()
	if err := a.SetArchived(ctx, "123@s.whatsapp.net", true); err != nil {
		t.Fatal(err)
	}
	chat, err := s.Chat("123@s.whatsapp.net")
	if err != nil || !chat.Archived {
		t.Fatalf("chat not archived: %+v, %v", chat, err)
	}
	if err := a.SetArchived(ctx, "123@s.whatsapp.net", false); err != nil {
		t.Fatal(err)
	}
	chat, err = s.Chat("123@s.whatsapp.net")
	if err != nil || chat.Archived {
		t.Fatalf("chat still archived: %+v, %v", chat, err)
	}
}

func TestExpiredMutes(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "c", Name: "Chat", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err := s.SetChatMuted("c", now-1); err != nil {
		t.Fatal(err)
	}
	chats, err := s.ExpiredMutes(now)
	if err != nil || len(chats) != 1 || chats[0] != "c" {
		t.Fatalf("ExpiredMutes() = %v, %v", chats, err)
	}
	chat, err := s.Chat("c")
	if err != nil || chat.Muted {
		t.Fatalf("expired mute still active: %+v, %v", chat, err)
	}
}
