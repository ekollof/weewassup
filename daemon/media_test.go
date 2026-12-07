package main

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestSafeComponent(t *testing.T) {
	cases := map[string]string{
		"15551230001@s.whatsapp.net": "15551230001_s.whatsapp.net",
		"../etc/passwd":              ".._etc_passwd",
		"":                           "unknown",
		"..":                         "unknown",
	}
	for in, want := range cases {
		if got := safeComponent(in); got != want {
			t.Errorf("safeComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMediaExtension(t *testing.T) {
	cases := []struct {
		mime, name, kind, want string
	}{
		{"image/jpeg", "", "image", ".jpg"},
		{"video/mp4", "", "video", ".mp4"},
		{"audio/ogg; codecs=opus", "", "audio", ".ogg"},
		{"application/pdf", "report.pdf", "document", ".pdf"},
		{"application/octet-stream", "", "document", ".bin"},
		{"image/png", "../../evil", "image", ".png"},
	}
	for _, c := range cases {
		if got := mediaExtension(c.mime, c.name, c.kind); got != c.want {
			t.Errorf("mediaExtension(%q,%q,%q) = %q, want %q",
				c.mime, c.name, c.kind, got, c.want)
		}
	}
}

func TestMediaRefFromMessage(t *testing.T) {
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype:   proto.String("image/jpeg"),
		Caption:    proto.String("hi"),
		FileLength: proto.Uint64(42),
	}}
	ref := mediaRefFromMessage(msg)
	if ref == nil || ref.Kind != "image" || ref.Size != 42 || ref.Caption != "hi" {
		t.Fatalf("unexpected media ref: %+v", ref)
	}
	if ref.Download == nil {
		t.Fatal("image message is not downloadable")
	}
	if mediaRefFromMessage(&waE2E.Message{Conversation: proto.String("x")}) != nil {
		t.Fatal("text message reported as media")
	}
}
