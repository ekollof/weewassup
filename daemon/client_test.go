package main

import (
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestExtractText(t *testing.T) {
	cases := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{"conversation", &waE2E.Message{Conversation: proto.String("hello")}, "hello"},
		{"history share notice", &waE2E.Message{
			MessageHistoryNotice: &waE2E.MessageHistoryNotice{},
		}, "[chat history shared]"},
		{"associated child", &waE2E.Message{
			AssociatedChildMessage: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{Conversation: proto.String("wrapped text")},
			},
		}, "wrapped text"},
		{"extended", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("rich")},
		}, "rich"},
		{"link preview", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:  proto.String("https://example.com"),
				Title: proto.String("Example"),
			},
		}, "https://example.com [link: Example]"},
		{"link title only", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Title: proto.String("Example"),
			},
		}, "[link: Example]"},
		{"link long title", &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:  proto.String("https://example.com"),
				Title: proto.String(strings.Repeat("x", 130)),
			},
		}, "https://example.com [link: " + strings.Repeat("x", 120) + "…]"},
		{"image", &waE2E.Message{
			ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look")},
		}, "[image] look"},
		{"document", &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				FileName: proto.String("notes.pdf"),
			},
		}, "[document: notes.pdf]"},
		{"contacts", &waE2E.Message{
			ContactsArrayMessage: &waE2E.ContactsArrayMessage{
				DisplayName: proto.String("Team"),
				Contacts: []*waE2E.ContactMessage{
					{DisplayName: proto.String("Alice")},
					{DisplayName: proto.String("Bob")},
				},
			},
		}, "[contacts: Team / Alice, Bob]"},
		{"event", &waE2E.Message{
			EventMessage: &waE2E.EventMessage{Name: proto.String("Street party")},
		}, "[event: Street party]"},
		{"poll", &waE2E.Message{
			PollCreationMessage: &waE2E.PollCreationMessage{
				Name: proto.String("Dinner?"),
				Options: []*waE2E.PollCreationMessage_Option{
					{OptionName: proto.String("Pizza")},
					{OptionName: proto.String("Sushi")},
				},
			},
		}, "[poll] Dinner? (Pizza / Sushi)"},
		{"payment request", &waE2E.Message{
			RequestPaymentMessage: &waE2E.RequestPaymentMessage{
				Amount1000:          proto.Uint64(12500),
				CurrencyCodeIso4217: proto.String("EUR"),
			},
		}, "[payment request: 12.50 EUR]"},
		{"reaction", &waE2E.Message{
			ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")},
		}, ""},
		{"album", &waE2E.Message{
			AlbumMessage: &waE2E.AlbumMessage{
				ExpectedImageCount: proto.Uint32(2),
				ExpectedVideoCount: proto.Uint32(1),
			},
		}, "[album: 2 photos, 1 video]"},
		{"protocol", &waE2E.Message{
			ProtocolMessage: &waE2E.ProtocolMessage{},
		}, ""},
		{"view once image", &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					ImageMessage: &waE2E.ImageMessage{},
				},
			},
		}, "[image]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractText(tc.msg); got != tc.want {
				t.Fatalf("extractText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestViewOnceText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "[view once]"},
		{"[image]", "[view once image]"},
		{"[video] look", "[view once] [video] look"},
		{"secret", "[view once] secret"},
	}
	for _, tc := range cases {
		if got := viewOnceText(tc.in); got != tc.want {
			t.Fatalf("viewOnceText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMessageTextQuote(t *testing.T) {
	a := &App{}
	quoted := func(quotedText string) *waE2E.Message {
		return &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String("answer"),
				ContextInfo: &waE2E.ContextInfo{
					StanzaID:      proto.String("orig"),
					Participant:   proto.String("123@s.whatsapp.net"),
					QuotedMessage: &waE2E.Message{Conversation: proto.String(quotedText)},
				},
			},
		}
	}
	if got := a.messageText(quoted("question")); got != "[reply to 123: question] answer" {
		t.Fatalf("messageText() = %q", got)
	}
	long := a.messageText(quoted(strings.Repeat("x", 200)))
	if !strings.HasPrefix(long, "[reply to 123: "+strings.Repeat("x", 80)+"…] ") {
		t.Fatalf("long quote not truncated: %q", long)
	}
	if got := a.messageText(&waE2E.Message{Conversation: proto.String("plain")}); got != "plain" {
		t.Fatalf("plain messageText() = %q", got)
	}
}

func TestMentionsMe(t *testing.T) {
	a := &App{me: "123@s.whatsapp.net"}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hi @123"),
		ContextInfo: &waE2E.ContextInfo{
			MentionedJID: []string{"123:4@s.whatsapp.net", "456@s.whatsapp.net"},
		},
	}}
	if !a.mentionsMe(msg) {
		t.Fatal("own device JID mention not detected")
	}
	other := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hi @456"),
		ContextInfo: &waE2E.ContextInfo{
			MentionedJID: []string{"456@s.whatsapp.net"},
		},
	}}
	if a.mentionsMe(other) {
		t.Fatal("other mention reported as own")
	}
	if a.mentionsMe(&waE2E.Message{Conversation: proto.String("plain")}) {
		t.Fatal("plain message reported as mention")
	}
}

func TestForwardedText(t *testing.T) {
	a := &App{}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hello"),
		ContextInfo: &waE2E.ContextInfo{
			IsForwarded: proto.Bool(true),
		},
	}}
	if got := a.messageText(msg); got != "[forwarded] hello" {
		t.Fatalf("messageText() = %q", got)
	}
}

func TestHistoryStubText(t *testing.T) {
	cases := []struct {
		kind   string
		params []string
		want   string
	}{
		{"GROUP_CREATE", nil, "group created"},
		{"GROUP_CHANGE_SUBJECT", []string{"New name"}, "group subject changed: New name"},
		{"GROUP_PARTICIPANT_ADD", []string{"Alice", "Bob", "Carol", "Dave"}, "members added: Alice, Bob, Carol"},
		{"GROUP_PARTICIPANT_LEAVE", nil, "member left"},
		{"CALL_MISSED_VIDEO", nil, "missed video call"},
		{"E2E_ENCRYPTED", nil, ""},
		{"VERIFIED_TRANSITION", nil, ""},
		{"SYNC_FAILED", nil, ""},
	}
	for _, tc := range cases {
		if got := historyStubText(tc.kind, tc.params); got != tc.want {
			t.Fatalf("historyStubText(%q) = %q, want %q", tc.kind, got, tc.want)
		}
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

func TestParseRecipientJIDRemovesDevice(t *testing.T) {
	jid, err := parseRecipientJID("15551230001:4@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if jid.Device != 0 || jid.RawAgent != 0 {
		t.Fatalf("recipient JID retains device addressing: %+v", jid)
	}
	if jid.User != "15551230001" || jid.Server != types.DefaultUserServer {
		t.Fatalf("recipient JID changed identity: %+v", jid)
	}
}
