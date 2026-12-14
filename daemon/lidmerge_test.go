package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMergeChatPair(t *testing.T) {
	s := testStore(t)
	stateDir := t.TempDir()
	a := &App{store: s, hub: newHub(), stateDir: stateDir}
	pn := "15551230001@s.whatsapp.net"
	lid := "123456789012345@lid"
	if err := s.UpsertChat(Chat{JID: pn, Name: "Alice Example", Kind: "dm", LastTS: 100}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertChat(Chat{JID: lid, Name: "Alice Example", Kind: "dm", LastTS: 200}); err != nil {
		t.Fatal(err)
	}
	// Media file belonging to the LID chat.
	srcDir := filepath.Join(stateDir, "media", safeComponent(lid))
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "pic.jpg")
	if err := os.WriteFile(srcFile, []byte("jpegdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	msgs := []Message{
		{Chat: pn, ID: "shared", TS: 10, Text: "phone copy", Sender: pn, SenderName: "Alice Example"},
		{Chat: pn, ID: "p2", TS: 20, Text: "older phone", Sender: pn, SenderName: "Alice Example"},
		{Chat: lid, ID: "shared", TS: 10, Text: "lid copy", Sender: lid, SenderName: "Alice Example"},
		{Chat: lid, ID: "l1", TS: 30, Text: "[image]", Sender: lid, SenderName: "Alice Example",
			MediaKind: "image", MediaPath: srcFile, MediaMIME: "image/jpeg"},
	}
	for _, m := range msgs {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.setReaction(messageReaction{chat: lid, id: "l1", reactor: lid, emoji: "👍", ts: 40}); err != nil {
		t.Fatal(err)
	}
	if err := a.mergeChatPair(lid, pn); err != nil {
		t.Fatal(err)
	}
	got, err := s.Messages(pn, 10, 0)
	if err != nil || len(got) != 3 {
		t.Fatalf("target messages = %+v, %v", got, err)
	}
	byID := map[string]Message{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if byID["shared"].Text != "phone copy" {
		t.Fatalf("target row should win conflict, got %q", byID["shared"].Text)
	}
	if byID["l1"].MediaPath == "" || byID["l1"].MediaPath == srcFile {
		t.Fatalf("media path not moved: %q", byID["l1"].MediaPath)
	}
	if data, err := os.ReadFile(byID["l1"].MediaPath); err != nil || string(data) != "jpegdata" {
		t.Fatalf("moved media missing: %v %q", err, data)
	}
	if byID["l1"].Reactions == "" {
		t.Fatal("reaction not moved")
	}
	if c, err := s.Chat(lid); err != nil || c.JID != "" {
		t.Fatalf("source chat still present: %+v %v", c, err)
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("source media file still exists (err=%v)", err)
	}
}
