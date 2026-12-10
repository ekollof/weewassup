package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestReparseRawAlbum(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	raw, err := proto.Marshal(&waE2E.Message{
		AlbumMessage: &waE2E.AlbumMessage{
			ExpectedImageCount: proto.Uint32(2),
			ExpectedVideoCount: proto.Uint32(1),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(Message{
		Chat: "c", ID: "m1", Sender: "s", SenderName: "s", TS: 1,
		Text: unsupportedMessageText, Raw: raw,
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: s}
	updated, err := a.Reparse("c", 10)
	if err != nil || updated != 1 {
		t.Fatalf("Reparse() = %d, %v", updated, err)
	}
	got, err := s.Messages("c", 10, 0)
	if err != nil || len(got) != 1 || got[0].Text != "[album: 2 photos, 1 video]" {
		t.Fatalf("reparsed message = %+v, %v", got, err)
	}
}

func TestMarkDeleted(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.InsertMessage(Message{
		Chat: "c", ID: "m1", Sender: "s", SenderName: "s", TS: 1,
		Text: "[image] secret", MediaKind: "image", MediaPath: "/tmp/x.jpg",
		Raw: []byte{1, 2, 3},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeleted("c", "m1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Messages("c", 10, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("Messages() = %+v, %v", got, err)
	}
	if got[0].Text != "[deleted]" || got[0].MediaKind != "" || got[0].MediaPath != "" {
		t.Fatalf("deleted message = %+v", got[0])
	}
}

func TestSetMessageEdit(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.InsertMessage(Message{
		Chat: "c", ID: "m1", Sender: "s", SenderName: "s", TS: 1,
		Text: "before", Raw: []byte{1, 2, 3},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMessageEdit("c", "m1", "after", []byte{4, 5}, true); err != nil {
		t.Fatal(err)
	}
	rows, err := s.RawMessages("c", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("RawMessages() = %+v, %v", rows, err)
	}
	if rows[0].Text != "after" || string(rows[0].Raw) != string([]byte{4, 5}) {
		t.Fatalf("edited row = %+v", rows[0])
	}
	msgs, err := s.Messages("c", 10, 0)
	if err != nil || len(msgs) != 1 || !msgs[0].MentionsMe {
		t.Fatalf("edited mentions = %+v, %v", msgs, err)
	}
}

func TestPresenceChatLookup(t *testing.T) {
	a := &App{
		presenceChat: map[string]string{"123@s.whatsapp.net": "chat"},
		presenceAt:   make(map[string]time.Time),
	}
	if got := a.presenceChatFor(types.NewJID("123", types.DefaultUserServer)); got != "chat" {
		t.Fatalf("presenceChatFor() = %q", got)
	}
	if got := a.presenceChatFor(types.NewJID("999", types.DefaultUserServer)); got != "" {
		t.Fatalf("unknown presence mapped to %q", got)
	}
}

func TestIngestNewsletter(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a := &App{store: s, hub: newHub()}
	jid := types.NewJID("123", types.NewsletterServer)
	a.ingestNewsletter(jid, "News", []*types.NewsletterMessage{{
		MessageID: types.MessageID("m1"),
		Timestamp: time.Unix(5000, 0),
		Message:   &waE2E.Message{Conversation: proto.String("hello")},
	}}, false)
	msgs, err := s.Messages(jid.String(), 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("Messages() = %+v, %v", msgs, err)
	}
	if msgs[0].Text != "hello" || msgs[0].SenderName != "News" ||
		msgs[0].Sender != jid.String() {
		t.Fatalf("newsletter message = %+v", msgs[0])
	}
	c, err := s.Chat(jid.String())
	if err != nil || c.Kind != "channel" || c.Name != "News" {
		t.Fatalf("newsletter chat = %+v, %v", c, err)
	}
}

func TestRecordGroupChanges(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a := &App{store: s, hub: newHub()}
	group := types.NewJID("123", types.GroupServer)
	alice := types.NewJID("456", types.DefaultUserServer)
	evt := &events.GroupInfo{
		JID:       group,
		Timestamp: time.Unix(1000, 0),
		Join:      []types.JID{alice},
		Promote:   []types.JID{alice},
		Name:      &types.GroupName{Name: "New name"},
		Ephemeral: &types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 86400},
	}
	a.recordGroupChanges(evt)
	msgs, err := s.Messages(group.String(), 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"456 joined",
		"456 is now an admin",
		"group subject changed: New name",
		"disappearing messages set to 1d",
	}
	if len(msgs) != len(want) {
		t.Fatalf("got %d system messages: %+v", len(msgs), msgs)
	}
	for i, text := range want {
		if msgs[i].Text != text || msgs[i].SenderName != "system" {
			t.Fatalf("message %d = %+v, want %q", i, msgs[i], text)
		}
	}
	a.recordGroupChanges(evt)
	again, err := s.Messages(group.String(), 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != len(want) {
		t.Fatalf("replayed event inserted duplicates: %+v", again)
	}
}

func TestDeleteAndClearChat(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "c", Name: "Chat", Kind: "dm", Unread: 2, LastTS: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(Message{
		Chat: "c", ID: "m1", Sender: "s", SenderName: "s", TS: 10, Text: "hello",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearChat("c"); err != nil {
		t.Fatal(err)
	}
	if msgs, err := s.Messages("c", 10, 0); err != nil || len(msgs) != 0 {
		t.Fatalf("ClearChat left messages: %+v, %v", msgs, err)
	}
	chat, err := s.Chat("c")
	if err != nil || chat.JID != "c" || chat.Unread != 0 {
		t.Fatalf("ClearChat chat = %+v, %v", chat, err)
	}
	if err := s.DeleteChat("c"); err != nil {
		t.Fatal(err)
	}
	chat, err = s.Chat("c")
	if err != nil || chat.JID != "" {
		t.Fatalf("DeleteChat chat = %+v, %v", chat, err)
	}
}

func TestMessageContent(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.InsertMessage(Message{
		Chat: "c", ID: "m1", Sender: "s", SenderName: "s", TS: 1,
		Text: "hello", Raw: []byte{1, 2, 3},
	}); err != nil {
		t.Fatal(err)
	}
	text, raw, err := s.MessageContent("c", "m1")
	if err != nil || text != "hello" || string(raw) != string([]byte{1, 2, 3}) {
		t.Fatalf("MessageContent() = %q, %v, %v", text, raw, err)
	}
}

func TestReplyValidation(t *testing.T) {
	a := &App{}
	ctx := context.Background()
	if err := a.Reply(ctx, "123@s.whatsapp.net", "", "id", ""); err == nil {
		t.Fatal("empty reply accepted")
	}
	if err := a.Reply(ctx, "123@s.whatsapp.net", "hi", "", ""); err == nil {
		t.Fatal("reply without target accepted")
	}
	if err := a.Reply(ctx, "123@newsletter", "hi", "id", ""); err == nil {
		t.Fatal("channel reply accepted")
	}
}

func TestMessageExpiration(t *testing.T) {
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hi"),
		ContextInfo: &waE2E.ContextInfo{
			Expiration: proto.Uint32(86400),
		},
	}}
	if got := messageExpiration(msg); got != 86400 {
		t.Fatalf("messageExpiration() = %d", got)
	}
	if got := expiresAt(100, 86400); got != 86500 {
		t.Fatalf("expiresAt() = %d", got)
	}
	if got := expiresAt(100, 0); got != 0 {
		t.Fatalf("expiresAt(0) = %d", got)
	}
}

func TestExpireMessages(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "c", Name: "Chat", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChatExpiration("c", 86400); err != nil {
		t.Fatal(err)
	}
	if got := s.ChatExpiration("c"); got != 86400 {
		t.Fatalf("ChatExpiration() = %d", got)
	}
	now := time.Now().Unix()
	for _, m := range []Message{
		{Chat: "c", ID: "old", TS: now - 10, Text: "old",
			ExpiresAt: now - 1, MediaPath: "/tmp/old.jpg"},
		{Chat: "c", ID: "new", TS: now - 5, Text: "new",
			ExpiresAt: now + 3600},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	visible, err := s.Messages("c", 10, 0)
	if err != nil || len(visible) != 1 || visible[0].ID != "new" {
		t.Fatalf("expired message visible: %+v, %v", visible, err)
	}
	chats, paths, err := s.ExpireMessages(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 1 || chats[0] != "c" ||
		len(paths) != 1 || paths[0] != "/tmp/old.jpg" {
		t.Fatalf("ExpireMessages() = %v, %v", chats, paths)
	}
	visible, err = s.Messages("c", 10, 0)
	if err != nil || len(visible) != 1 || visible[0].ID != "new" {
		t.Fatalf("remaining messages = %+v, %v", visible, err)
	}
}

func TestSetExpiration(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.UpsertChat(Chat{JID: "123@s.whatsapp.net", Name: "Alice", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s}
	ctx := context.Background()
	if seconds, label, err := a.SetExpiration(ctx, "123@s.whatsapp.net", "24h"); err != nil ||
		seconds != 86400 || label != "1d" {
		t.Fatalf("SetExpiration(24h) = %d, %q, %v", seconds, label, err)
	}
	if got := s.ChatExpiration("123@s.whatsapp.net"); got != 86400 {
		t.Fatalf("ChatExpiration() = %d", got)
	}
	if seconds, label, err := a.SetExpiration(ctx, "123@s.whatsapp.net", "off"); err != nil ||
		seconds != 0 || label != "off" {
		t.Fatalf("SetExpiration(off) = %d, %q, %v", seconds, label, err)
	}
	if _, _, err := a.SetExpiration(ctx, "123@s.whatsapp.net", "5m"); err == nil {
		t.Fatal("unsupported timer accepted")
	}
}

func TestReplyTargets(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, m := range []Message{
		{Chat: "c", ID: "m1", TS: 1, Text: "hello", SenderName: "Alice"},
		{Chat: "c", ID: "m2", TS: 2, Text: "system line", SenderName: "system", IsGroup: true},
		{Chat: "c", ID: "m3", TS: 3, Text: "[deleted]"},
		{Chat: "c", ID: "m4", TS: 4, Text: "recent", SenderName: "Bob"},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{store: s}
	got, err := a.ReplyTargets("c", 10)
	if err != nil || len(got) != 2 || got[0].ID != "m1" || got[1].ID != "m4" {
		t.Fatalf("ReplyTargets() = %+v, %v", got, err)
	}
}

func TestOwnMessagesAndDelete(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, m := range []Message{
		{Chat: "c@s.whatsapp.net", ID: "m1", TS: 1, Text: "mine", FromMe: true},
		{Chat: "c@s.whatsapp.net", ID: "m2", TS: 2, Text: "theirs", SenderName: "Alice"},
		{Chat: "c@s.whatsapp.net", ID: "m3", TS: 3, Text: "[deleted]", FromMe: true},
		{Chat: "c@s.whatsapp.net", ID: "m4", TS: 4, Text: "system", SenderName: "system", FromMe: true},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s, hub: newHub()}
	own, err := a.OwnMessages("c@s.whatsapp.net", 10)
	if err != nil || len(own) != 1 || own[0].ID != "m1" {
		t.Fatalf("OwnMessages() = %+v, %v", own, err)
	}
	if err := a.DeleteMessage(context.Background(), "c@s.whatsapp.net", "m1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages("c@s.whatsapp.net", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.ID == "m1" && m.Text != "[deleted]" {
			t.Fatalf("delete left %+v", m)
		}
	}
	if err := a.DeleteMessage(context.Background(), "c@s.whatsapp.net", "m2"); err == nil {
		t.Fatal("deleting someone else's message succeeded")
	}
}

func TestEditTargetsAndEdit(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "c@s.whatsapp.net"
	for _, m := range []Message{
		{Chat: chat, ID: "m1", TS: 1, Text: "hello", FromMe: true},
		{Chat: chat, ID: "m2", TS: 2, Text: "[image]", FromMe: true, MediaKind: "image"},
		{Chat: chat, ID: "m3", TS: 3, Text: "theirs", SenderName: "Alice"},
		{Chat: chat, ID: "m4", TS: 4, Text: "[deleted]", FromMe: true},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s, hub: newHub()}
	ctx := context.Background()
	own, err := a.EditTargets(chat, 10)
	if err != nil || len(own) != 1 || own[0].ID != "m1" {
		t.Fatalf("EditTargets() = %+v, %v", own, err)
	}
	if err := a.EditMessage(ctx, chat, "m1", "edited"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(chat, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.ID == "m1" && m.Text != "edited" {
			t.Fatalf("edit left %+v", m)
		}
	}
	if err := a.EditMessage(ctx, chat, "m3", "nope"); err == nil {
		t.Fatal("editing someone else's message succeeded")
	}
	if err := a.EditMessage(ctx, chat, "m2", "caption"); err == nil {
		t.Fatal("editing media succeeded")
	}
}

func TestForwardMessage(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	src := "a@s.whatsapp.net"
	dst := "b@s.whatsapp.net"
	if _, err := s.InsertMessage(Message{
		Chat: src, ID: "m1", TS: 1, Text: "hello", FromMe: true,
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	targets, err := a.ForwardTargets(src, 10)
	if err != nil || len(targets) != 1 || targets[0].ID != "m1" {
		t.Fatalf("ForwardTargets() = %+v, %v", targets, err)
	}
	if err := a.ForwardMessage(context.Background(), dst, src, "m1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(dst, 10, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "[forwarded] hello" {
		t.Fatalf("forwarded messages = %+v, %v", msgs, err)
	}
}

func TestForwardMedia(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	src := "a@s.whatsapp.net"
	dst := "b@s.whatsapp.net"
	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(Message{
		Chat: src, ID: "m1", TS: 1, Text: "[document: note.txt]",
		FromMe: true, MediaKind: "document", MediaPath: path,
		MediaMIME: "text/plain", MediaName: "note.txt", MediaSize: 5,
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	targets, err := a.ForwardTargets(src, 10)
	if err != nil || len(targets) != 1 || targets[0].ID != "m1" {
		t.Fatalf("ForwardTargets() = %+v, %v", targets, err)
	}
	if err := a.ForwardMessage(context.Background(), dst, src, "m1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(dst, 10, 0)
	if err != nil || len(msgs) != 1 || msgs[0].MediaKind != "document" ||
		msgs[0].MediaPath != path || !strings.Contains(msgs[0].Text, "[forwarded]") {
		t.Fatalf("forwarded media = %+v, %v", msgs, err)
	}
}

func TestForwardLinkPreview(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	src := "a@s.whatsapp.net"
	dst := "b@s.whatsapp.net"
	srcMsg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("https://example.com"),
		Title:       proto.String("Example"),
		Description: proto.String("An example page"),
		MatchedText: proto.String("https://example.com"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("old-quote"),
		},
	}}
	if _, err := s.InsertMessage(Message{
		Chat: src, ID: "m1", TS: 1,
		Text:   "https://example.com [link: Example]",
		FromMe: true, Raw: marshalRaw(srcMsg),
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	if err := a.ForwardMessage(context.Background(), dst, src, "m1"); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(dst, 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("forwarded messages = %+v, %v", msgs, err)
	}
	_, raw, err := s.MessageContent(dst, msgs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var got waE2E.Message
	if err := proto.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	e := got.GetExtendedTextMessage()
	if e == nil || e.GetTitle() != "Example" ||
		e.GetDescription() != "An example page" ||
		e.GetText() != "https://example.com" {
		t.Fatalf("forwarded preview = %+v", e)
	}
	if !e.GetContextInfo().GetIsForwarded() ||
		e.GetContextInfo().GetQuotedMessage() != nil {
		t.Fatalf("forwarded context = %+v", e.GetContextInfo())
	}
	if !strings.Contains(msgs[0].Text, "[forwarded]") ||
		!strings.Contains(msgs[0].Text, "[link: Example]") {
		t.Fatalf("forwarded text = %q", msgs[0].Text)
	}
}

func TestMediaTargets(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "c@s.whatsapp.net"
	for _, m := range []Message{
		{Chat: chat, ID: "m1", TS: 1, Text: "[image]", MediaKind: "image",
			Raw: []byte{1, 2}},
		{Chat: chat, ID: "m2", TS: 2, Text: "[image]", MediaKind: "image",
			MediaPath: "/tmp/a.jpg", Raw: []byte{1}},
		{Chat: chat, ID: "m3", TS: 3, Text: "[image]", MediaKind: "image"},
		{Chat: chat, ID: "m4", TS: 4, Text: "text"},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{store: s}
	got, err := a.MediaTargets(chat, 10)
	if err != nil || len(got) != 1 || got[0].ID != "m1" ||
		len(got[0].Raw) == 0 {
		t.Fatalf("MediaTargets() = %+v, %v", got, err)
	}
}

func TestPinTargets(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "c@s.whatsapp.net"
	for _, m := range []Message{
		{Chat: chat, ID: "m1", TS: 1, Text: "hello"},
		{Chat: chat, ID: "m2", TS: 2, Text: "[deleted]"},
		{Chat: chat, ID: "m3", TS: 3, Text: "system", SenderName: "system"},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s, hub: newHub()}
	got, err := a.PinTargets(chat, 10)
	if err != nil || len(got) != 1 || got[0].ID != "m1" {
		t.Fatalf("PinTargets() = %+v, %v", got, err)
	}
	if err := a.PinMessage(context.Background(), chat, "m1", true); err != nil {
		t.Fatal(err)
	}
	if err := a.PinMessage(context.Background(), chat, "missing", true); err == nil {
		t.Fatal("pinned a missing message")
	}
}

func TestContactsMock(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, c := range []Chat{
		{JID: "a@s.whatsapp.net", Name: "Alice", Kind: "dm"},
		{JID: "120363000000000001@g.us", Name: "Group", Kind: "group"},
	} {
		if err := s.UpsertChat(c); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{mock: true, store: s}
	contacts, err := a.Contacts(context.Background())
	if err != nil || len(contacts) != 1 || contacts[0].Name != "Alice" {
		t.Fatalf("Contacts() = %+v, %v", contacts, err)
	}
}

func TestExportChat(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "a@s.whatsapp.net"
	if err := s.UpsertChat(Chat{JID: chat, Name: "Alice", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Message{
		{Chat: chat, ID: "m1", Sender: chat, SenderName: "Alice", TS: 100, Text: "hello"},
		{Chat: chat, ID: "m2", Sender: "me@s.whatsapp.net", SenderName: "me", TS: 200, Text: "hi", FromMe: true},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{store: s, stateDir: t.TempDir()}
	path, err := a.ExportChat(chat, "txt")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"Chat: Alice", "hello", "me", "hi"} {
		if !strings.Contains(text, want) {
			t.Fatalf("export missing %q:\n%s", want, text)
		}
	}
}

func TestUnresolvedChatName(t *testing.T) {
	cases := []struct {
		name string
		jid  string
		want bool
	}{
		{"", "1@s.whatsapp.net", true},
		{"1@s.whatsapp.net", "1@s.whatsapp.net", true},
		{"31612345678", "1@s.whatsapp.net", true},
		{"+31 6 1234", "1@s.whatsapp.net", true},
		{".", "1@s.whatsapp.net", true},
		{"Alice", "1@s.whatsapp.net", false},
		{"example.org", "1@s.whatsapp.net", false},
		{"🙂", "1@s.whatsapp.net", false},
	}
	for _, tc := range cases {
		if got := unresolvedChatName(tc.name, tc.jid); got != tc.want {
			t.Fatalf("unresolvedChatName(%q) = %v, want %v",
				tc.name, got, tc.want)
		}
	}
}

func TestReceiptStatus(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "a@s.whatsapp.net"
	if _, err := s.InsertMessage(Message{
		Chat: chat, ID: "m1", TS: 1, Text: "sent", FromMe: true,
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: s, hub: newHub()}
	a.onReceipt(&events.Receipt{
		MessageSource: types.MessageSource{Chat: types.NewJID("a", types.DefaultUserServer)},
		MessageIDs:    []types.MessageID{"m1"},
		Type:          types.ReceiptTypeRead,
	})
	msgs, err := s.Messages(chat, 10, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Status != 2 {
		t.Fatalf("receipt status = %+v, %v", msgs, err)
	}
	changed, err := s.SetMessageStatus(chat, "m1", 1)
	if err != nil || changed {
		t.Fatalf("status regression changed=%v err=%v", changed, err)
	}
}

func TestClearLocalChat(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := "a@s.whatsapp.net"
	if err := s.UpsertChat(Chat{JID: chat, Name: "Alice", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(Message{
		Chat: chat, ID: "m1", TS: 1, Text: "hello",
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub(), stateDir: t.TempDir()}
	if err := a.ClearLocalChat(context.Background(), chat); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(chat, 10, 0)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("messages after clear = %+v, %v", msgs, err)
	}
	if c, err := s.Chat(chat); err != nil || c.JID != chat {
		t.Fatalf("chat after clear = %+v, %v", c, err)
	}
}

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

func TestHistoryAnchorSkipsUnsupportedMessage(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	const chat = "120363000000000001@g.us"
	_, err = s.InsertBatch([]Message{
		{Chat: chat, ID: "visible", TS: 1, Text: "ordinary message"},
		{Chat: chat, ID: "placeholder", TS: 2, Text: unsupportedMessageText},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestHistoryAnchor(chat)
	if err != nil || got.ID != "visible" {
		t.Fatalf("history anchor = %q, %v", got.ID, err)
	}
}

func TestMessageCopiesIncludeOnlyUncachedImagesAndPlaceholders(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	const chat = "120363000000000001@g.us"
	const sender = "15551230001@s.whatsapp.net"
	_, err = s.InsertBatch([]Message{
		{Chat: chat, ID: "missing", Sender: chat, IsGroup: true, TS: 1, Text: "[image]", MediaKind: "image", MediaSize: 1024},
		{Chat: chat, ID: "saved", TS: 2, Text: "[image]", MediaKind: "image", MediaPath: "/cached.jpg"},
		{Chat: chat, ID: "large", Sender: sender, TS: 3, Text: "[image]", MediaKind: "image", MediaSize: maxMediaBytes + 1},
		{Chat: chat, ID: "unknown", Sender: sender, TS: 4, Text: unsupportedMessageText},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.MessagesNeedingCopies(chat, 10, true)
	if err != nil || len(got) != 1 || got[0].ID != "unknown" {
		t.Fatalf("messages needing copies before sender repair = %+v, %v", got, err)
	}
	inserted, err := s.InsertBatch([]Message{
		{Chat: chat, ID: "missing", Sender: sender},
		{Chat: chat, ID: "never-saved", Sender: sender},
	})
	if err != nil || inserted != 0 {
		t.Fatalf("bodyless history replay = %d inserted, %v", inserted, err)
	}
	got, err = s.MessagesNeedingCopies(chat, 10, true)
	if err != nil || len(got) != 2 || got[0].ID != "missing" || got[1].ID != "unknown" {
		t.Fatalf("messages needing copies = %+v, %v", got, err)
	}
	if got[0].Sender != sender || got[0].Text != "[image]" {
		t.Fatalf("bodyless history did not preserve the image and repair its sender: %+v", got[0])
	}
	got, err = s.MessagesNeedingCopies(chat, 10, false)
	if err != nil || len(got) != 1 || got[0].ID != "unknown" {
		t.Fatalf("messages needing copies with downloads disabled = %+v, %v", got, err)
	}
}
