package main

import (
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// Mock mode exists so the WeeChat UI, buffer handling, sending, history and
// receipts can be exercised without linking a real phone. It never touches
// the network.

func (a *App) seedMock() error {
	chats, err := a.store.ListChats(10)
	if err != nil {
		return err
	}
	if len(chats) > 0 {
		return nil
	}
	now := time.Now().Unix()
	seed := []struct {
		chat Chat
		msgs []Message
	}{
		{
			chat: Chat{JID: "15551230001@s.whatsapp.net", Name: "Alice Example", Kind: "dm", LastTS: now - 60},
			msgs: []Message{
				{Chat: "15551230001@s.whatsapp.net", ChatName: "Alice Example", ID: "mock-a1", Sender: "15551230001@s.whatsapp.net", SenderName: "Alice Example", TS: now - 3000, Text: "Hey, testing the new client", Starred: true},
				{Chat: "15551230001@s.whatsapp.net", ChatName: "Alice Example", ID: "mock-poll1", Sender: "15551230001@s.whatsapp.net", SenderName: "Alice Example", TS: now - 1200, Text: "[poll] Lunch? (Pizza / Sushi)", Raw: marshalRaw(buildPollMessage(nil, "Lunch?", []string{"Pizza", "Sushi"}, 1))},
				{Chat: "15551230001@s.whatsapp.net", ChatName: "Alice Example", ID: "mock-a2", Sender: "mock@s.whatsapp.net", SenderName: "me", TS: now - 2900, Text: "It works", FromMe: true},
				{Chat: "15551230001@s.whatsapp.net", ChatName: "Alice Example", ID: "mock-a3", Sender: "15551230001@s.whatsapp.net", SenderName: "Alice Example", TS: now - 60, Text: "Nice. Group buffers too?"},
			},
		},
		{
			chat: Chat{JID: "120363000000000001@g.us", Name: "Test Group", Kind: "group", LastTS: now - 120},
			msgs: []Message{
				{Chat: "120363000000000001@g.us", ChatName: "Test Group", ID: "mock-g1", Sender: "15551230002@s.whatsapp.net", SenderName: "Bob", TS: now - 2400, Text: "Hello group", IsGroup: true},
				{Chat: "120363000000000001@g.us", ChatName: "Test Group", ID: "mock-g2", Sender: "15551230003@s.whatsapp.net", SenderName: "Carol", TS: now - 120, Text: "Second message", IsGroup: true},
			},
		},
	}
	for _, s := range seed {
		if err := a.store.UpsertChat(s.chat); err != nil {
			return err
		}
		for _, m := range s.msgs {
			if _, err := a.store.InsertMessage(m); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) emitMockChats() {
	chats, err := a.store.ListChats(500)
	if err != nil {
		return
	}
	for _, c := range chats {
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
	a.hub.broadcast(eventPresence{
		Event: "presence", Chat: "15551230001@s.whatsapp.net",
		Unavailable: false,
	})
}

func (a *App) mockSend(chat, text string, jid types.JID) error {
	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         fmt.Sprintf("mock-%d", time.Now().UnixNano()),
		Sender:     "mock@s.whatsapp.net",
		SenderName: "me",
		TS:         time.Now().Unix(),
		Text:       text,
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	return nil
}

func (a *App) mockUpload(chat, path, caption string, jid types.JID) error {
	name := path
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	kind := guessMediaKind(name, mimeType)
	var size int64
	if st, err := os.Stat(path); err == nil {
		size = st.Size()
	}
	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         fmt.Sprintf("mock-%d", time.Now().UnixNano()),
		Sender:     "mock@s.whatsapp.net",
		SenderName: "me",
		TS:         time.Now().Unix(),
		Text:       mediaLabel(kind, name, caption),
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
		MediaKind:  kind,
		MediaPath:  path,
		MediaMIME:  mimeType,
		MediaName:  name,
		MediaSize:  size,
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	return nil
}
