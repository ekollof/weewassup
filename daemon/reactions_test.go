package main

import (
	"context"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestReactionsReplaceAndRemovePerAuthor(t *testing.T) {
	dir := t.TempDir()
	a, err := NewApp(filepath.Join(dir, "sock"), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Shutdown)

	const chat = "15551230001@s.whatsapp.net"
	target, err := a.store.reactionTarget(chat, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		history, err := a.history(chat, 1, 0)
		if err != nil || len(history) != 1 || history[0].ID != target.ID || history[0].Reactions != want {
			t.Fatalf("history = %+v, %v; want reactions %q", history, err, want)
		}
	}
	// WhatsApp history attaches reaction snapshots to the original message.
	snapshot := &waWeb.WebMessageInfo{
		Key: &waCommon.MessageKey{ID: &target.ID},
		Reactions: []*waWeb.Reaction{{
			Key:               &waCommon.MessageKey{},
			Text:              proto.String("👍"),
			SenderTimestampMS: proto.Int64(1),
		}},
	}
	a.ingestHistoryReactions(types.NewJID("15551230001", types.DefaultUserServer), snapshot)
	check("👍 1")
	if err := a.sendReaction(context.Background(), chat, "", "👍"); err != nil {
		t.Fatal(err)
	}
	check("👍 2")
	a.applyReaction(messageReaction{chat, target.ID, chat, "❤️", 2, ""})
	check("❤️ 1 · 👍 1")
	a.applyReaction(messageReaction{chat, target.ID, chat, "", 3, ""})
	a.applyReaction(messageReaction{chat, target.ID, chat, "❤️", 2, ""})
	check("👍 1")
	if err := a.sendReaction(context.Background(), chat, target.ID, ""); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestReactionReplayClearsOnlyItsLegacyPlaceholder(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	const chat = "15551230001@s.whatsapp.net"
	_, err = s.InsertBatch([]Message{
		{Chat: chat, ID: "original", TS: 1, Text: "hello"},
		{Chat: chat, ID: "reaction-event", TS: 2, Text: unsupportedMessageText},
		{Chat: chat, ID: "unrelated", TS: 3, Text: unsupportedMessageText},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := messageReaction{chat, "original", chat, "👍", 2000, "reaction-event"}
	if _, err := s.setReaction(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Messages(chat, 10, 0)
	if err != nil || len(got) != 2 || got[0].ID != "original" ||
		got[0].Reactions != "👍 1" || got[1].ID != "unrelated" {
		t.Fatalf("history after reaction replay = %+v, %v", got, err)
	}
}
