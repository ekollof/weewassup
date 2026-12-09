package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSearchMessages(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, jid := range []string{"a@s.whatsapp.net", "b@s.whatsapp.net"} {
		if err := s.UpsertChat(Chat{JID: jid, Name: jid, Kind: "dm"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	for _, m := range []Message{
		{Chat: "a@s.whatsapp.net", ID: "a1", TS: 1, Text: "hello world"},
		{Chat: "b@s.whatsapp.net", ID: "b1", TS: 2, Text: "hello again"},
		{Chat: "a@s.whatsapp.net", ID: "a2", TS: 3, Text: "100% done"},
		{Chat: "a@s.whatsapp.net", ID: "a3", TS: 4, Text: "hello expired",
			ExpiresAt: now - 1},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SearchMessages("hello", "", 50)
	if err != nil || len(got) != 2 {
		t.Fatalf("SearchMessages(hello) = %+v, %v", got, err)
	}
	got, err = s.SearchMessages("hello", "a@s.whatsapp.net", 50)
	if err != nil || len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("chat search = %+v, %v", got, err)
	}
	got, err = s.SearchMessages("100%", "", 50)
	if err != nil || len(got) != 1 || got[0].ID != "a2" {
		t.Fatalf("percent search = %+v, %v", got, err)
	}
}

func TestSearchValidation(t *testing.T) {
	a := &App{}
	if _, err := a.Search("  ", "", 50); err == nil {
		t.Fatal("empty search accepted")
	}
	_ = context.Background()
}
