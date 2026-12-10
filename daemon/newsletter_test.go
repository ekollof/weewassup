package main

import (
	"context"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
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
