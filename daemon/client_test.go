package main

import (
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestExtractText(t *testing.T) {
	cases := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{"conversation", &waE2E.Message{Conversation: proto.String("hello")}, "hello"},
		{"extended", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("rich")},
		}, "rich"},
		{"image", &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look")},
		}, "[image] look"},
		{"document", &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				FileName: proto.String("notes.pdf"),
			},
		}, "[document: notes.pdf]"},
		{"reaction", &waE2E.Message{
			ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")},
		}, ""},
		{"protocol", &waE2E.Message{
			ProtocolMessage: &waE2E.ProtocolMessage{},
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractText(tc.msg); got != tc.want {
				t.Fatalf("extractText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQRLines(t *testing.T) {
	lines := qrLines("2@test-ref")
	if len(lines) < 5 {
		t.Fatalf("expected a QR code, got %d lines", len(lines))
	}
	if !strings.Contains(strings.Join(lines, ""), "█") {
		t.Fatal("QR output contains no block characters")
	}
}
