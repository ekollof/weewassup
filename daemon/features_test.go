package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMessageStarFlag(t *testing.T) {
	s := testStore(t)
	chat := "15551230001@s.whatsapp.net"
	if _, err := s.InsertMessage(Message{
		Chat: chat, ID: "m1", TS: 10, Text: "hello",
		Sender: chat, SenderName: "Alice Example",
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{mock: true, store: s, hub: newHub()}
	if err := a.SetStarred(context.Background(), chat, "m1", true); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.FlaggedMessages(chat, "starred", 10)
	if err != nil || len(msgs) != 1 || msgs[0].ID != "m1" || !msgs[0].Starred {
		t.Fatalf("flagged = %+v, %v", msgs, err)
	}
	if err := a.SetStarred(context.Background(), chat, "m1", false); err != nil {
		t.Fatal(err)
	}
	msgs, _ = s.FlaggedMessages(chat, "starred", 10)
	if len(msgs) != 0 {
		t.Fatalf("unstarred still listed: %+v", msgs)
	}
	if err := a.SetKept(context.Background(), chat, "m1", true); err != nil {
		t.Fatal(err)
	}
	kept, _ := s.FlaggedMessages(chat, "kept", 10)
	if len(kept) != 1 {
		t.Fatalf("kept = %+v", kept)
	}
}

func TestPinnedChatOrderAndDescription(t *testing.T) {
	s := testStore(t)
	for _, c := range []Chat{
		{JID: "a@s.whatsapp.net", Name: "Alice Example", Kind: "dm", LastTS: 100},
		{JID: "b@s.whatsapp.net", Name: "Bob Example", Kind: "dm", LastTS: 200},
	} {
		if err := s.UpsertChat(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetChatPinned("a@s.whatsapp.net", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChatDescription("a@s.whatsapp.net", "weekend plans"); err != nil {
		t.Fatal(err)
	}
	chats, err := s.ListChats(10)
	if err != nil || len(chats) != 2 {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	if chats[0].JID != "a@s.whatsapp.net" || !chats[0].Pinned ||
		chats[0].Description != "weekend plans" {
		t.Fatalf("pinned chat not first: %+v", chats[0])
	}
}

func TestPruneMediaByAgeAndSize(t *testing.T) {
	s := testStore(t)
	chat := "15551230001@s.whatsapp.net"
	now := int64(1_700_000_000)
	for _, m := range []Message{
		{Chat: chat, ID: "old", TS: now - 40*24*3600, Text: "[image]", MediaKind: "image", MediaPath: "/tmp/old.jpg", MediaSize: 100},
		{Chat: chat, ID: "new", TS: now - 3600, Text: "[image]", MediaKind: "image", MediaPath: "/tmp/new.jpg", MediaSize: 100},
	} {
		if _, err := s.InsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := s.PruneMedia(30, 0, now)
	if err != nil || len(paths) != 1 || paths[0] != "/tmp/old.jpg" {
		t.Fatalf("age prune paths=%v err=%v", paths, err)
	}
	msgs, _ := s.Messages(chat, 10, 0)
	if len(msgs) != 2 {
		t.Fatalf("messages after prune = %d", len(msgs))
	}
	for _, m := range msgs {
		if m.ID == "old" && m.MediaPath != "" {
			t.Fatalf("old media path not cleared: %+v", m)
		}
	}
	// Size cap of 0 bytes-worth (1 MiB cap with 100-byte file stays).
	paths, err = s.PruneMedia(0, 1, now)
	if err != nil || len(paths) != 0 {
		t.Fatalf("size prune paths=%v err=%v", paths, err)
	}
}

func TestPollTargetsAndVoteMock(t *testing.T) {
	s := testStore(t)
	a := &App{mock: true, store: s, hub: newHub(), stateDir: t.TempDir()}
	chat := "15551230001@s.whatsapp.net"
	poll := buildPollMessage(nil, "Lunch?", []string{"Pizza", "Sushi"}, 1)
	if _, err := s.InsertMessage(Message{
		Chat: chat, ID: "p1", TS: 10, Text: a.messageText(poll),
		Sender: chat, SenderName: "Alice Example", Raw: marshalRaw(poll),
	}); err != nil {
		t.Fatal(err)
	}
	targets, err := a.PollTargets(chat, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	if targets[0].PollName != "Lunch?" ||
		len(targets[0].Options) != 2 || targets[0].Options[0] != "Pizza" {
		t.Fatalf("poll target = %+v", targets[0])
	}
	if err := a.VotePoll(context.Background(), chat, "p1", []string{"Sushi"}); err != nil {
		t.Fatal(err)
	}
	if err := a.VotePoll(context.Background(), chat, "p1",
		[]string{"Pizza", "Sushi"}); err != nil {
		t.Fatal(err)
	}
	foundMulti := false
	msgs2, _ := s.Messages(chat, 10, 0)
	for _, m := range msgs2 {
		if strings.Contains(m.Text, "[poll vote: Pizza, Sushi]") {
			foundMulti = true
		}
	}
	if !foundMulti {
		t.Fatalf("multi-option vote not stored: %+v", msgs2)
	}
	msgs, _ := s.Messages(chat, 10, 0)
	found := false
	for _, m := range msgs {
		if strings.Contains(m.Text, "[poll vote: Sushi]") {
			found = true
		}
	}
	if !found {
		t.Fatalf("vote message not stored: %+v", msgs)
	}
	if err := a.CreatePoll(context.Background(), chat, "When?", []string{"Now"}, 1); err == nil {
		t.Fatal("single-option poll accepted")
	}
	if err := a.CreatePoll(context.Background(), chat, "When?", []string{"Now", "Later"}, 1); err != nil {
		t.Fatal(err)
	}
}

func TestLocationAndContactText(t *testing.T) {
	a := &App{}
	loc := &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(52.370216),
		DegreesLongitude: proto.Float64(4.895168),
		Name:             proto.String("Example Cafe"),
	}}
	text := a.messageText(loc)
	if !strings.Contains(text, "52.370216,4.895168") ||
		!strings.Contains(text, "openstreetmap.org") ||
		!strings.Contains(text, "Example Cafe") {
		t.Fatalf("location text = %q", text)
	}
	contact := &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
		DisplayName: proto.String("Alice Example"),
		Vcard:       proto.String("BEGIN:VCARD\nVERSION:3.0\nFN:Alice Example\nTEL;TYPE=CELL:+15551230001\nEND:VCARD"),
	}}
	text = a.messageText(contact)
	if !strings.Contains(text, "+15551230001") {
		t.Fatalf("contact text = %q", text)
	}
	if got := vcardPhone("TEL;TYPE=CELL:+15551230001"); got != "+15551230001" {
		t.Fatalf("vcardPhone = %q", got)
	}
	if _, _, err := parseLatLng("52.37", "4.89"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseLatLng("north", "4.89"); err == nil {
		t.Fatal("invalid latitude accepted")
	}
}

func TestGroupSettingsMockAndExportFormats(t *testing.T) {
	s := testStore(t)
	dir := t.TempDir()
	a := &App{mock: true, store: s, hub: newHub(), stateDir: dir}
	chat := "120363000000000001@g.us"
	if err := s.UpsertChat(Chat{JID: chat, Name: "Test Group", Kind: "group"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(Message{
		Chat: chat, ID: "g1", TS: 10, Text: "hello <b>group</b>",
		Sender: "15551230002@s.whatsapp.net", SenderName: "Bob", IsGroup: true,
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.UpdateGroupSettings(ctx, chat, "description", "new topic"); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateGroupSettings(ctx, chat, "locked", "on"); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateGroupSettings(ctx, chat, "bogus", "x"); err == nil {
		t.Fatal("unknown setting accepted")
	}
	stored, _ := s.Chat(chat)
	if stored.Description != "new topic" {
		t.Fatalf("description = %q", stored.Description)
	}
	for format, want := range map[string]string{
		"json": `"hello <b>group</b>"`,
		"html": "hello &lt;b&gt;group&lt;/b&gt;",
		"txt":  "hello <b>group</b>",
	} {
		path, err := a.ExportChat(chat, format)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s export missing %q:\n%s", format, want, data)
		}
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Fatalf("%s export mode = %v", format, st.Mode())
		}
	}
	if _, err := a.ExportChat(chat, "xml"); err == nil {
		t.Fatal("xml export accepted")
	}
}

func TestResolveAccountDirs(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	dir, sock, err := resolveAccountDirs("work", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(dir, filepath.Join("weewassup", "work")) {
		t.Fatalf("account dir = %q", dir)
	}
	if sock != "/run/user/1000/weewassup/work.sock" {
		t.Fatalf("account sock = %q", sock)
	}
	// Explicit paths win over the account namespace.
	dir, sock, err = resolveAccountDirs("work", "/tmp/state", "/tmp/sock")
	if err != nil || dir != "/tmp/state" || sock != "/tmp/sock" {
		t.Fatalf("explicit = %q %q %v", dir, sock, err)
	}
	if _, _, err := resolveAccountDirs("../evil", "", ""); err == nil {
		t.Fatal("path-traversal account accepted")
	}
	// No account: historical defaults.
	dir, sock, err = resolveAccountDirs("", "", "")
	if err != nil || sock != "/run/user/1000/weewassup/weewassup.sock" {
		t.Fatalf("default = %q %q %v", dir, sock, err)
	}
}

func TestGroupSettingsPhotoMock(t *testing.T) {
	s := testStore(t)
	a := &App{mock: true, store: s, hub: newHub(), stateDir: t.TempDir()}
	chat := "120363000000000001@g.us"
	if err := s.UpsertChat(Chat{JID: chat, Name: "Test Group", Kind: "group"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	jpeg := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(jpeg, []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateGroupSettings(ctx, chat, "photo", jpeg); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(png, []byte{0x89, 'P', 'N', 'G'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateGroupSettings(ctx, chat, "photo", png); err == nil {
		t.Fatal("non-JPEG group photo accepted")
	}
	if err := a.UpdateGroupSettings(ctx, chat, "photo", "/nonexistent/photo.jpg"); err == nil {
		t.Fatal("missing group photo accepted")
	}
	if err := a.UpdateGroupSettings(ctx, chat, "photo", "remove"); err != nil {
		t.Fatal(err)
	}
}

func TestPresenceAutoCount(t *testing.T) {
	a := &App{presenceAuto: -1}
	if a.presenceAutoCount() != 15 {
		t.Fatalf("default = %d", a.presenceAutoCount())
	}
	a.presenceAuto = 0
	if a.presenceAutoCount() != 0 {
		t.Fatalf("disabled = %d", a.presenceAutoCount())
	}
	a.presenceAuto = 3
	if a.presenceAutoCount() != 3 {
		t.Fatalf("custom = %d", a.presenceAutoCount())
	}
	_ = time.Now
}
