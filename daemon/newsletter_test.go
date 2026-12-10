package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestNewsletterTargetParsing(t *testing.T) {
	jid, invite, err := newsletterTarget("https://whatsapp.com/channel/0029Va7NyK0KwqSa2TL4tY3F")
	if err != nil || jid != types.EmptyJID || invite != "0029Va7NyK0KwqSa2TL4tY3F" {
		t.Fatalf("link = %v %q %v", jid, invite, err)
	}
	jid, invite, err = newsletterTarget("12345@newsletter")
	if err != nil || jid.Server != types.NewsletterServer || invite != "" {
		t.Fatalf("jid = %v %q %v", jid, invite, err)
	}
	if _, invite, err = newsletterTarget("0029Va7NyK0KwqSa2TL4tY3F?x=1"); err != nil || invite != "0029Va7NyK0KwqSa2TL4tY3F" {
		t.Fatalf("bare code = %q %v", invite, err)
	}
	for _, bad := range []string{
		"", "https://example.com/channel/abc", "a@b.example",
		"https://whatsapp.com/channel/", "not a code!",
	} {
		if _, _, err := newsletterTarget(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestIngestNewsletterMediaMetadata(t *testing.T) {
	s := testStore(t)
	a := &App{store: s, hub: newHub(), dlSem: make(chan struct{}, 2)}
	jid := types.NewJID("123", types.NewsletterServer)
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:  proto.String("pic"),
		Mimetype: proto.String("image/jpeg"),
	}}
	items := []*types.NewsletterMessage{{
		MessageID: types.MessageID("img1"),
		Timestamp: time.Unix(5000, 0),
		Message:   img,
	}}
	a.ingestNewsletter(jid, "News", items, false)
	msgs, err := s.Messages(jid.String(), 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("Messages() = %+v, %v", msgs, err)
	}
	if msgs[0].MediaKind != "image" || msgs[0].MediaMIME != "image/jpeg" {
		t.Fatalf("media metadata = %+v", msgs[0])
	}
	// Re-ingesting the same post (duplicate) must not duplicate the row
	// or panic while queueing a download for the missing file.
	a.ingestNewsletter(jid, "News", items, true)
	msgs, _ = s.Messages(jid.String(), 10, 0)
	if len(msgs) != 1 {
		t.Fatalf("after duplicate ingest = %+v", msgs)
	}
}

func TestFollowNewsletterMockValidation(t *testing.T) {
	a := &App{mock: true}
	ctx := context.Background()
	if _, _, err := a.FollowNewsletter(ctx, "https://example.com/x"); err == nil {
		t.Fatal("non-WhatsApp link accepted")
	}
	// A well-formed channel link gets past validation and fails only on
	// mock mode, proving the invite-code path was taken.
	_, _, err := a.FollowNewsletter(ctx, "https://whatsapp.com/channel/0029Va7NyK0KwqSa2TL4tY3F")
	if err == nil || !strings.Contains(err.Error(), "mock") {
		t.Fatalf("valid link in mock mode = %v", err)
	}
	if _, _, err := a.UnfollowNewsletter(ctx, "123@newsletter", ""); err == nil ||
		!strings.Contains(err.Error(), "mock") {
		t.Fatalf("unfollow by JID in mock mode = %v", err)
	}
	if _, _, err := a.UnfollowNewsletter(ctx, "", ""); err == nil {
		t.Fatal("empty unfollow accepted")
	}
}
