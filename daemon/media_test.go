package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestMarshalRawStripsThumbnailsOverCap(t *testing.T) {
	thumb := make([]byte, 300<<10)
	for i := range thumb {
		thumb[i] = byte(i)
	}
	msg := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		URL:           proto.String("https://example.invalid/doc"),
		Mimetype:      proto.String("application/pdf"),
		FileName:      proto.String("report.pdf"),
		MediaKey:      []byte("0123456789abcdef0123456789abcdef"),
		JPEGThumbnail: thumb,
	}}
	raw := marshalRaw(msg)
	if len(raw) == 0 {
		t.Fatal("document over the raw cap marshaled to nothing (download keys lost)")
	}
	var back waE2E.Message
	if err := proto.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	dm := back.GetDocumentMessage()
	if dm == nil || len(dm.GetMediaKey()) == 0 || dm.GetFileName() != "report.pdf" {
		t.Fatalf("stored raw lost download fields: %+v", dm)
	}
	if len(dm.GetJPEGThumbnail()) != 0 {
		t.Fatal("thumbnail not stripped from stored raw")
	}
	if len(msg.GetDocumentMessage().GetJPEGThumbnail()) == 0 {
		t.Fatal("original message thumbnail was mutated")
	}
}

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

func TestMessagesNeedingDownloadKindFilter(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	for i, kind := range []string{"image", "video", "audio", "document"} {
		if _, err := s.InsertMessage(Message{
			Chat: "c@s.whatsapp.net", ID: string(rune('a' + i)),
			TS: int64(i + 1), Text: "[" + kind + "]",
			MediaKind: kind, MediaSize: 10, Raw: []byte("raw"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	all, err := s.MessagesNeedingDownload("c@s.whatsapp.net", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("unfiltered targets = %d, want 4", len(all))
	}

	previewable, err := s.MessagesNeedingDownload("c@s.whatsapp.net", 10, "image", "video", "document")
	if err != nil {
		t.Fatal(err)
	}
	if len(previewable) != 3 {
		t.Fatalf("previewable targets = %d, want 3", len(previewable))
	}
	for _, m := range previewable {
		if m.MediaKind == "audio" {
			t.Fatalf("audio leaked into previewable targets")
		}
	}

	// The downloadmedia path is chat-kind agnostic: groups and newsletters
	// resolve targets exactly like DMs.
	for chat, kind := range map[string]string{
		"12345-6789@g.us":      "image",
		"120207000@newsletter": "video",
	} {
		if _, err := s.InsertMessage(Message{
			Chat: chat, ID: "m1", TS: 9, Text: "[" + kind + "]",
			MediaKind: kind, MediaSize: 10, Raw: []byte("raw"),
		}); err != nil {
			t.Fatal(err)
		}
		got, err := s.MessagesNeedingDownload(chat, 10, "image", "video")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].MediaKind != kind {
			t.Fatalf("targets for %s = %+v, want one %s", chat, got, kind)
		}
	}
}

func TestDownloadChatMediaGuards(t *testing.T) {
	if err := (&App{}).DownloadChatMedia(context.Background(), "x@s.whatsapp.net", 5); err == nil ||
		!strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled guard = %v", err)
	}
	a := &App{mediaEnabled: true, mock: true}
	if err := a.DownloadChatMedia(context.Background(), "x@s.whatsapp.net", 5); err == nil ||
		!strings.Contains(err.Error(), "mock") {
		t.Fatalf("mock guard = %v", err)
	}
}
