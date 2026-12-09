package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServeDoesNotRemoveNonSocketPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weewassup.sock")
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &App{socketPath: path}
	err := a.Serve()
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("Serve() error = %v, want non-socket path error", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("socket path was removed: %v", err)
	}
	if string(got) != "keep me" {
		t.Fatalf("socket path contents = %q, want %q", got, "keep me")
	}
}

func TestShutdownDoesNotRemoveAnotherListenersSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weewassup.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	a := &App{socketPath: path, hub: newHub(), closed: make(chan struct{})}
	a.Shutdown()

	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatalf("non-owner shutdown removed the listening socket: %v", err)
	}
	conn.Close()
}

func TestGroupInfoFetchIgnoresCachedGroupName(t *testing.T) {
	const jid = "120363000000000001@g.us"
	a := &App{
		groupName:       map[string]string{jid: "Cached name"},
		groupInfoLoaded: make(map[string]bool),
		groupBusy:       make(map[string]bool),
	}

	if !a.beginGroupInfoFetch(jid) {
		t.Fatal("cached group name prevented participant metadata fetch")
	}
	if a.beginGroupInfoFetch(jid) {
		t.Fatal("duplicate group info fetch was allowed while busy")
	}
	a.finishGroupInfoFetch(jid, false)
	if !a.beginGroupInfoFetch(jid) {
		t.Fatal("failed group info fetch was not retryable")
	}
	a.finishGroupInfoFetch(jid, true)
	if a.beginGroupInfoFetch(jid) {
		t.Fatal("successful group info fetch was not cached")
	}
}

func TestResyncWaiterOnlyMatchesRequestedChat(t *testing.T) {
	waiter := make(chan struct{}, 1)
	a := &App{syncWait: map[string]chan struct{}{
		"120363000000000001@g.us": waiter,
	}}
	if a.resyncWaiter("120363000000000001@g.us") != waiter {
		t.Fatal("requested resync chat did not return its waiter")
	}
	if a.resyncWaiter("120363000000000002@g.us") != nil {
		t.Fatal("unrequested chat returned a resync waiter")
	}
}

func TestDirectMessageDoesNotNeedSenderResync(t *testing.T) {
	dir := t.TempDir()
	a, err := NewApp(filepath.Join(dir, "weewassup.sock"), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Shutdown)

	const jid = "15551230001@s.whatsapp.net"
	chat, err := a.store.Chat(jid)
	if err != nil || chat.JID != jid || chat.NeedsSync {
		t.Fatalf("direct chat lookup = %+v, %v", chat, err)
	}
	chats, err := a.store.ListChats(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, chat := range chats {
		if chat.JID == jid {
			if chat.NeedsSync {
				t.Fatal("direct chat was flagged for sender repair")
			}
			return
		}
	}
	t.Fatal("mock direct chat missing from list")
}

func TestHistoryRepairsUnsupportedMessage(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	m := Message{Chat: "120363000000000001@g.us", ID: "wrapped", IsGroup: true,
		Text: unsupportedMessageText}
	if inserted, err := s.InsertMessage(m); err != nil || !inserted {
		t.Fatalf("insert placeholder = %v, %v", inserted, err)
	}
	original := m
	m.Text = "recovered caption"
	m.MediaKind = "image"
	if inserted, err := s.InsertBatch([]Message{m, original}); err != nil || inserted != 0 {
		t.Fatalf("replay existing message = %d inserted, %v", inserted, err)
	}
	got, err := s.Messages(m.Chat, 10, 0)
	if err != nil || len(got) != 1 || got[0].Text != m.Text || got[0].MediaKind != m.MediaKind {
		t.Fatalf("history after replay = %+v, %v", got, err)
	}
}
