package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var errNotPaired = fmt.Errorf("not paired: run /cwassup connect and scan the QR code, or /cwassup pair <phone>")

func parseJID(s string) (types.JID, error) {
	if s == "" {
		return types.EmptyJID, fmt.Errorf("empty JID")
	}
	jid, err := types.ParseJID(s)
	if err != nil {
		return types.EmptyJID, err
	}
	if jid.Server == "" {
		return types.EmptyJID, fmt.Errorf("JID %q has no server", s)
	}
	return jid, nil
}

func supportedChat(jid types.JID) bool {
	switch jid.Server {
	case types.DefaultUserServer, types.GroupServer, types.HiddenUserServer,
		types.NewsletterServer:
		return true
	default:
		return false
	}
}

func parseRecipientJID(s string) (types.JID, error) {
	jid, err := parseJID(s)
	if err != nil {
		return types.EmptyJID, err
	}
	if !supportedChat(jid) {
		return types.EmptyJID, fmt.Errorf("unsupported chat %s", s)
	}
	return jid.ToNonAD(), nil
}

func kindFor(jid types.JID) string {
	if jid.Server == types.GroupServer {
		return "group"
	}
	if jid.Server == types.NewsletterServer {
		return "channel"
	}
	return "dm"
}

// Login starts the WhatsApp connection. A stored session is resumed; a fresh
// session emits a QR code event stream until it is linked.
func (a *App) Login(ctx context.Context) error {
	if a.mock {
		a.hub.broadcast(eventStatus{Event: "status", State: "connected", Me: "mock@s.whatsapp.net"})
		a.emitMockChats()
		return nil
	}
	a.cliMu.Lock()
	defer a.cliMu.Unlock()
	return a.loginLocked(ctx)
}

func (a *App) loginLocked(ctx context.Context) error {
	if a.cli == nil {
		return fmt.Errorf("client unavailable")
	}
	if a.cli.IsConnected() {
		if a.cli.IsLoggedIn() {
			a.setState("connected", a.cli.Store.ID.String(), "")
		}
		return nil
	}
	if a.cli.Store.ID != nil {
		a.setState("connecting", a.cli.Store.ID.String(), "")
		if err := a.cli.Connect(); err != nil {
			a.setState("disconnected", "", "")
			return err
		}
		if a.cli.IsLoggedIn() {
			a.setState("connected", a.cli.Store.ID.String(), "")
		}
		return nil
	}

	a.cancelQR()
	qrCtx, cancel := context.WithCancel(context.Background())
	ch, err := a.cli.GetQRChannel(qrCtx)
	if err != nil {
		cancel()
		return err
	}
	a.mu.Lock()
	a.qrCancel = cancel
	a.state = "qr"
	a.mu.Unlock()
	a.hub.broadcast(eventStatus{Event: "status", State: "qr"})
	if err := a.cli.Connect(); err != nil {
		cancel()
		a.cancelQR()
		a.setState("disconnected", "", "")
		return err
	}
	go a.qrLoop(ch)
	return nil
}

func (a *App) qrLoop(ch <-chan whatsmeow.QRChannelItem) {
	for item := range ch {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			a.hub.broadcast(eventQR{
				Event:   "qr",
				Lines:   qrLines(item.Code),
				Expires: int(item.Timeout.Seconds()),
			})
		case whatsmeow.QRChannelEventError:
			msg := "QR pairing error"
			if item.Error != nil {
				msg = item.Error.Error()
			}
			a.hub.broadcast(eventError{Event: "error", Message: msg})
		case "success":
			me := ""
			if a.cli != nil && a.cli.Store.ID != nil {
				me = a.cli.Store.ID.String()
			}
			a.setState("connected", me, "")
		case "timeout":
			a.setState("disconnected", "", "QR code expired")
			a.hub.broadcast(eventError{Event: "error", Message: "QR code expired; run /cwassup connect again"})
		}
	}
	a.cancelQR()
}

func qrLines(code string) []string {
	qr, err := qrcode.New(code, qrcode.Medium)
	if err != nil {
		return []string{code}
	}
	qr.DisableBorder = false
	text := qr.ToSmallString(true)
	text = strings.TrimRight(text, "\n")
	return strings.Split(text, "\n")
}

// Pair requests a phone-number pairing code instead of a QR code.
func (a *App) Pair(ctx context.Context, phone string) error {
	if a.mock {
		return fmt.Errorf("pairing is disabled in mock mode")
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return fmt.Errorf("usage: /cwassup pair <international phone, digits only>")
	}
	a.cliMu.Lock()
	defer a.cliMu.Unlock()
	if a.cli == nil {
		return fmt.Errorf("client unavailable")
	}
	if a.cli.Store.ID != nil {
		return fmt.Errorf("already paired; /cwassup logout -yes first")
	}
	a.cancelQR()
	a.cli.Disconnect()
	a.setState("connecting", "", "")
	if err := a.cli.Connect(); err != nil {
		a.setState("disconnected", "", "")
		return err
	}
	code, err := a.cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		a.setState("disconnected", "", "")
		return err
	}
	a.mu.Lock()
	a.state = "paircode"
	a.mu.Unlock()
	a.hub.broadcast(eventStatus{Event: "status", State: "paircode"})
	a.hub.broadcast(eventPairCode{Event: "paircode", Code: code})
	return nil
}

func (a *App) Reconnect(ctx context.Context) error {
	if a.mock {
		return nil
	}
	a.cliMu.Lock()
	defer a.cliMu.Unlock()
	if a.cli == nil {
		return fmt.Errorf("client unavailable")
	}
	a.cancelQR()
	a.cli.Disconnect()
	a.setState("connecting", "", "")
	return a.loginLocked(ctx)
}

func (a *App) Logout(ctx context.Context) error {
	if a.mock {
		a.hub.broadcast(eventStatus{Event: "status", State: "logged_out"})
		return nil
	}
	a.cliMu.Lock()
	defer a.cliMu.Unlock()
	if a.cli == nil {
		return fmt.Errorf("client unavailable")
	}
	a.cancelQR()
	var logoutErr error
	if a.cli.Store.ID != nil {
		logoutErr = a.cli.Logout(ctx)
	}
	a.cli.Disconnect()
	if a.cli.Store.ID != nil {
		// Logout failed (usually because the server was unreachable):
		// still drop the local session so re-pairing is possible.
		if err := a.cli.Store.Delete(ctx); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.state = "logged_out"
	a.me = ""
	a.mu.Unlock()
	a.hub.broadcast(eventStatus{Event: "status", State: "logged_out"})
	if err := a.buildClient(ctx); err != nil {
		return err
	}
	return logoutErr
}

func (a *App) Send(ctx context.Context, chat, text string) error {
	if chat == "" {
		return fmt.Errorf("no chat")
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("empty message")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	if a.mock {
		return a.mockSend(chat, text, jid)
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	expiration := a.chatExpiration(chat)
	msg := &waE2E.Message{Conversation: proto.String(text)}
	if expiration > 0 {
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
			ContextInfo: &waE2E.ContextInfo{
				Expiration: proto.Uint32(uint32(expiration)),
			},
		}}
	}
	resp, err := a.cli.SendMessage(ctx, jid, msg)
	if err != nil {
		return err
	}
	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         string(resp.ID),
		Sender:     a.selfJID(),
		SenderName: "me",
		TS:         resp.Timestamp.Unix(),
		Text:       text,
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
		ExpiresAt:  expiresAt(resp.Timestamp.Unix(), expiration),
		Raw:        marshalRaw(msg),
	}
	inserted, err := a.store.InsertMessage(m)
	if err != nil {
		return err
	}
	if inserted {
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
	}
	return nil
}

// SendTyping relays a composing/paused state to WhatsApp. Failures are
// non-fatal: typing is cosmetic and should never surface as a send error.
func (a *App) SendTyping(ctx context.Context, chat, state string) error {
	if chat == "" {
		return nil
	}
	jid, err := parseJID(chat)
	if err != nil || !supportedChat(jid) {
		return nil
	}
	if a.mock || a.cli == nil || !a.cli.IsLoggedIn() {
		return nil
	}
	var presence types.ChatPresence
	switch state {
	case "composing":
		presence = types.ChatPresenceComposing
	case "paused":
		presence = types.ChatPresencePaused
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.cli.SendChatPresence(ctx, jid, presence, types.ChatPresenceMediaText); err != nil {
		log.Printf("typing %s: %v", chat, err)
	}
	return nil
}

// ReplyTargets returns recent messages that can be quoted.
func (a *App) ReplyTargets(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, limit*2, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, limit)
	for _, m := range all {
		if m.SenderName == "system" || m.Text == "[deleted]" || m.Text == "" {
			continue
		}
		out = append(out, m)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// OwnMessages returns recent outgoing messages for selection.
func (a *App) OwnMessages(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, limit*2, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, limit)
	for _, m := range all {
		if !m.FromMe || m.Text == "" || m.Text == "[deleted]" ||
			m.SenderName == "system" {
			continue
		}
		out = append(out, m)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// DeleteMessage revokes one of the user's own messages for everyone.
func (a *App) DeleteMessage(ctx context.Context, chat, id string) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	target, err := a.store.reactionTarget(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	if !target.FromMe {
		return fmt.Errorf("you can only delete your own messages")
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		if _, err := a.cli.RevokeMessage(ctx, jid, types.MessageID(id)); err != nil {
			return err
		}
	}
	if err := a.store.MarkDeleted(chat, id); err != nil {
		return err
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: id, Kind: "delete",
	})
	return nil
}

// EditTargets returns recent outgoing text messages for editing.
func (a *App) EditTargets(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, limit*2, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, limit)
	for _, m := range all {
		if !m.FromMe || m.MediaKind != "" || m.Text == "" ||
			m.Text == "[deleted]" || m.SenderName == "system" {
			continue
		}
		out = append(out, m)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// EditMessage replaces the text of one of the user's own messages.
func (a *App) EditMessage(ctx context.Context, chat, id, text string) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("empty message")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	fromMe, oldText, mediaKind, raw, err := a.store.MessageEditContent(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	if !fromMe {
		return fmt.Errorf("you can only edit your own messages")
	}
	if mediaKind != "" || oldText == "" || oldText == "[deleted]" {
		return fmt.Errorf("only text messages can be edited")
	}
	content := &waE2E.Message{Conversation: proto.String(text)}
	if len(raw) > 0 {
		var old waE2E.Message
		if proto.Unmarshal(raw, &old) == nil {
			if ci := messageContext(&old); ci != nil {
				content = &waE2E.Message{
					ExtendedTextMessage: &waE2E.ExtendedTextMessage{
						Text:        proto.String(text),
						ContextInfo: ci,
					},
				}
			}
		}
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		edit := a.cli.BuildEdit(jid, types.MessageID(id), content)
		if _, err := a.cli.SendMessage(ctx, jid, edit); err != nil {
			return err
		}
	}
	display := a.messageText(content)
	if err := a.store.SetMessageEdit(chat, id, display,
		marshalRaw(content), false); err != nil {
		return err
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: id, Kind: "edit",
	})
	return nil
}

// ForwardTargets returns recent text messages that can be forwarded.
func (a *App) ForwardTargets(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, limit*2, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, limit)
	for _, m := range all {
		if m.Text == "" || m.Text == "[deleted]" ||
			m.SenderName == "system" {
			continue
		}
		if m.MediaKind != "" && m.MediaPath == "" {
			continue
		}
		out = append(out, m)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// ForwardMessage re-sends a stored text message to another chat with
// WhatsApp's forwarded marker.
func (a *App) ForwardMessage(ctx context.Context, targetChat, sourceChat, id string) error {
	if targetChat == "" || sourceChat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	jid, err := parseRecipientJID(targetChat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	src, err := a.store.MessageForForward(sourceChat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	expiration := a.chatExpiration(targetChat)
	var msg *waE2E.Message
	var mediaPath, mediaKind, mediaMIME, mediaName string
	var mediaSize int64
	if src.MediaKind != "" {
		if src.MediaPath == "" {
			return fmt.Errorf("media is not downloaded; run /cwassup resync first")
		}
		if src.MediaKind != "image" && src.MediaKind != "video" &&
			src.MediaKind != "audio" && src.MediaKind != "document" {
			return fmt.Errorf("this media type cannot be forwarded")
		}
		st, err := os.Stat(src.MediaPath)
		if err != nil {
			return fmt.Errorf("media file is missing: %w", err)
		}
		if st.Size() > maxMediaBytes {
			return fmt.Errorf("media is larger than %d MiB", maxMediaBytes>>20)
		}
		data, err := os.ReadFile(src.MediaPath)
		if err != nil {
			return err
		}
		mimeType := src.MediaMIME
		if mimeType == "" {
			mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(src.MediaPath)))
			if mimeType == "" {
				mimeType = http.DetectContentType(data)
			}
		}
		name := src.MediaName
		if name == "" {
			name = filepath.Base(src.MediaPath)
		}
		caption := ""
		if len(src.Raw) > 0 {
			var raw waE2E.Message
			if proto.Unmarshal(src.Raw, &raw) == nil {
				if media := mediaRefFromMessage(&raw); media != nil {
					caption = media.Caption
				}
			}
		}
		var upload whatsmeow.UploadResponse
		if !a.mock {
			if a.cli == nil || !a.cli.IsLoggedIn() {
				return errNotPaired
			}
			upload, err = a.cli.Upload(ctx, data, uploadTypeFor(src.MediaKind))
			if err != nil {
				return err
			}
		}
		msg = buildMediaMessage(src.MediaKind, mimeType, name, caption,
			upload, data)
		attachForwardContext(msg, expiration)
		mediaPath = src.MediaPath
		mediaKind = src.MediaKind
		mediaMIME = mimeType
		mediaName = name
		mediaSize = int64(len(data))
	} else {
		var preview *waE2E.ExtendedTextMessage
		text := ""
		if len(src.Raw) > 0 {
			var raw waE2E.Message
			if proto.Unmarshal(src.Raw, &raw) == nil {
				if e := unwrapContent(&raw).GetExtendedTextMessage(); e != nil {
					preview = proto.Clone(e).(*waE2E.ExtendedTextMessage)
					preview.ContextInfo = nil
					text = e.GetText()
				} else if conversation := unwrapContent(&raw).GetConversation(); conversation != "" {
					text = conversation
				}
			}
		}
		if text == "" {
			text = stripLinkLabel(src.Text)
		}
		text = strings.TrimPrefix(text, "[forwarded] ")
		if text == "" && (preview == nil || (preview.GetTitle() == "" &&
			preview.GetDescription() == "" && preview.GetMatchedText() == "")) {
			return fmt.Errorf("nothing to forward")
		}
		if preview != nil {
			preview.Text = proto.String(text)
			msg = &waE2E.Message{ExtendedTextMessage: preview}
		} else {
			msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String(text),
			}}
		}
		attachForwardContext(msg, expiration)
	}
	var resp whatsmeow.SendResponse
	if !a.mock {
		resp, err = a.cli.SendMessage(ctx, jid, msg)
		if err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	messageID := string(resp.ID)
	if messageID == "" {
		messageID = fmt.Sprintf("fwd-%d-%s", time.Now().UnixNano(), id)
	}
	if !resp.Timestamp.IsZero() {
		now = resp.Timestamp.Unix()
	}
	m := Message{
		Chat:       targetChat,
		ChatName:   a.chatName(targetChat, ""),
		ID:         messageID,
		Sender:     a.selfJID(),
		SenderName: "me",
		TS:         now,
		Text:       a.messageText(msg),
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
		MediaKind:  mediaKind,
		MediaPath:  mediaPath,
		MediaMIME:  mediaMIME,
		MediaName:  mediaName,
		MediaSize:  mediaSize,
		ExpiresAt:  expiresAt(now, expiration),
		Raw:        marshalRaw(msg),
	}
	inserted, err := a.store.InsertMessage(m)
	if err != nil {
		return err
	}
	if inserted {
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
		if c, err := a.store.Chat(targetChat); err == nil {
			a.hub.broadcast(eventChat{Event: "chat", Chat: c})
		}
	}
	return nil
}

// PinTargets returns recent messages that can be pinned or unpinned.
func (a *App) PinTargets(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, limit*2, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, limit)
	for _, m := range all {
		if m.Text == "" || m.Text == "[deleted]" || m.SenderName == "system" {
			continue
		}
		out = append(out, m)
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// PinMessage pins or unpins a message for everyone in the chat.
func (a *App) PinMessage(ctx context.Context, chat, id string, pin bool) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	target, err := a.store.reactionTarget(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	sender := types.EmptyJID
	if !target.FromMe {
		sender, _ = parseJID(target.Sender)
	}
	if a.mock {
		return nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	pinType := waE2E.PinInChatMessage_PIN_FOR_ALL
	if !pin {
		pinType = waE2E.PinInChatMessage_UNPIN_FOR_ALL
	}
	msg := &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{
		Key:               a.cli.BuildMessageKey(jid, sender, types.MessageID(id)),
		Type:              pinType.Enum(),
		SenderTimestampMS: proto.Int64(time.Now().UnixMilli()),
	}}
	_, err = a.cli.SendMessage(ctx, jid, msg)
	return err
}

// Reply sends a text message quoting an existing stored message.
func (a *App) Reply(ctx context.Context, chat, text, targetID, targetSender string) error {
	if chat == "" {
		return fmt.Errorf("no chat")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("empty message")
	}
	if targetID == "" {
		return fmt.Errorf("no message to reply to")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	if a.mock {
		return a.mockSend(chat, text, jid)
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	quotedText, raw, err := a.store.MessageContent(chat, targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message being replied to is no longer stored")
	}
	if err != nil {
		return err
	}
	if quotedText == "[deleted]" {
		return fmt.Errorf("cannot reply to a deleted message")
	}
	quoted := &waE2E.Message{}
	if len(raw) > 0 {
		if proto.Unmarshal(raw, quoted) != nil {
			quoted = nil
		} else if extractText(quoted) == "" && mediaRefFromMessage(quoted) == nil {
			quoted = nil
		}
	}
	if quoted == nil {
		quoted = &waE2E.Message{Conversation: proto.String(quotedText)}
	}
	ci := &waE2E.ContextInfo{
		StanzaID:      proto.String(targetID),
		QuotedMessage: quoted,
	}
	if targetSender != "" {
		ci.Participant = proto.String(targetSender)
	}
	expiration := a.chatExpiration(chat)
	if expiration > 0 {
		ci.Expiration = proto.Uint32(uint32(expiration))
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String(text),
		ContextInfo: ci,
	}}
	resp, err := a.cli.SendMessage(ctx, jid, msg)
	if err != nil {
		return err
	}
	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         string(resp.ID),
		Sender:     a.selfJID(),
		SenderName: "me",
		TS:         resp.Timestamp.Unix(),
		Text:       a.messageText(msg),
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
		ExpiresAt:  expiresAt(resp.Timestamp.Unix(), expiration),
		Raw:        marshalRaw(msg),
	}
	inserted, err := a.store.InsertMessage(m)
	if err != nil {
		return err
	}
	if inserted {
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
		if c, err := a.store.Chat(chat); err == nil {
			a.hub.broadcast(eventChat{Event: "chat", Chat: c})
		}
	}
	return nil
}

func (a *App) Read(ctx context.Context, chat, msgID, sender string, ts int64) error {
	if chat == "" || msgID == "" || ts == 0 {
		return nil
	}
	if a.mock {
		return a.store.ClearUnread(chat)
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return nil
	}
	cj, err := parseJID(chat)
	if err != nil {
		return err
	}
	if cj.Server == types.NewsletterServer {
		return a.store.ClearUnread(chat)
	}
	sj := cj
	if sender != "" {
		if parsed, err := parseJID(sender); err == nil {
			sj = parsed
		}
	}
	if err := a.cli.MarkRead(ctx, []types.MessageID{types.MessageID(msgID)}, time.Unix(ts, 0), cj, sj); err != nil {
		return err
	}
	return a.store.ClearUnread(chat)
}

func (a *App) handleEvent(raw any) {
	switch evt := raw.(type) {
	case *events.Connected:
		me := ""
		if a.cli != nil && a.cli.Store.ID != nil {
			me = a.cli.Store.ID.String()
		}
		a.setState("connected", me, "")
		go a.syncContacts()
		go a.syncNewsletters()
		go a.syncChatState()
		go a.syncGroups()
		go a.subscribeRecentPresence()
		go a.refreshChatNames()
	case *events.Disconnected:
		a.setState("disconnected", "", "")
	case *events.LoggedOut:
		a.setState("logged_out", "", "unpaired from phone")
		a.hub.broadcast(eventError{Event: "error", Message: "This device was unlinked from WhatsApp"})
	case *events.StreamReplaced:
		a.setState("disconnected", "", "")
		a.hub.broadcast(eventError{Event: "error", Message: "WhatsApp session replaced by another client"})
	case *events.ConnectFailure:
		a.setState("disconnected", "", "")
		a.hub.broadcast(eventError{Event: "error", Message: "connect failed: " + evt.Message})
	case *events.PairError:
		a.hub.broadcast(eventError{Event: "error", Message: "pairing failed: " + evt.Error.Error()})
	case *events.TemporaryBan:
		a.hub.broadcast(eventError{Event: "error", Message: "temporarily banned: " + evt.String()})
	case *events.HistorySync:
		a.ingestHistory(evt)
	case *events.Message:
		a.onMessage(evt)
	case *events.ChatPresence:
		a.onChatPresence(evt)
	case *events.Presence:
		a.onPresence(evt)
	case *events.DeleteChat, *events.ClearChat:
		a.handleChatState(evt)
	case *events.Receipt:
		a.onReceipt(evt)
	case *events.Mute:
		a.applyMute(evt)
	case *events.Archive:
		a.applyArchive(evt)
	case *events.Pin:
		a.applyPin(evt)
	case *events.Star:
		a.applyStar(evt)
	case *events.NewsletterLiveUpdate:
		go a.handleNewsletterUpdate(evt)
	case *events.UndecryptableMessage:
		if !evt.IsUnavailable {
			log.Printf("undecryptable message in %s from %s", evt.Info.Chat, evt.Info.Sender)
		}
	case *events.GroupInfo:
		if evt.Name != nil {
			a.rememberGroup(evt.JID.String(), evt.Name.Name)
		}
		a.recordGroupChanges(evt)
	}
}

// applyEdit updates an existing message after an edit event.
func (a *App) applyEdit(evt *events.Message) {
	text := a.messageText(evt.Message)
	if text == "" || text == unsupportedMessageText {
		return
	}
	chat := evt.Info.Chat.String()
	mentionsMe := evt.IsGroupMentioned || a.mentionsMe(evt.Message)
	if err := a.store.SetMessageEdit(chat, evt.Info.ID, text, marshalRaw(evt.Message), mentionsMe); err != nil {
		log.Printf("edit message %s/%s: %v", chat, evt.Info.ID, err)
		return
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: evt.Info.ID, Kind: "edit",
	})
}

// onReceipt advances sent DM messages to delivered/read.
func (a *App) onReceipt(evt *events.Receipt) {
	if evt == nil || (evt.Chat.Server != types.DefaultUserServer &&
		evt.Chat.Server != types.HiddenUserServer) {
		return
	}
	status := 0
	switch evt.Type {
	case types.ReceiptTypeDelivered:
		status = 1
	case types.ReceiptTypeRead:
		status = 2
	default:
		return
	}
	chat := evt.Chat.String()
	for _, id := range evt.MessageIDs {
		changed, err := a.store.SetMessageStatus(chat, string(id), status)
		if err != nil {
			log.Printf("receipt %s/%s: %v", chat, id, err)
			continue
		}
		if changed {
			a.hub.broadcast(eventMessageStatus{
				Event: "message_status", Chat: chat, ID: string(id),
				Status: status,
			})
		}
	}
}

// applyDelete marks a revoked message as deleted.
func (a *App) applyDelete(chat, id string) {
	if chat == "" || id == "" {
		return
	}
	if err := a.store.MarkDeleted(chat, id); err != nil {
		log.Printf("delete message %s/%s: %v", chat, id, err)
		return
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: id, Kind: "delete",
	})
}

type revokeTarget struct {
	chat string
	id   string
}

// stubParams resolves JIDs in history stub parameters to display names.
func (a *App) stubParams(params []string) []string {
	if len(params) == 0 {
		return params
	}
	out := make([]string, len(params))
	for i, param := range params {
		out[i] = param
		if jid, err := parseJID(param); err == nil {
			if name := a.displayName(jid, ""); name != "" {
				out[i] = name
			}
		}
	}
	return out
}

// onChatPresence forwards typing and recording state to the plugin, which
// feeds WeeChat's built-in typing plugin.
func (a *App) onChatPresence(evt *events.ChatPresence) {
	if evt.IsFromMe || evt.Chat.Server == types.NewsletterServer ||
		!supportedChat(evt.Chat) {
		return
	}
	name := ""
	if !evt.Sender.IsEmpty() {
		name = a.displayName(evt.Sender, "")
	}
	media := ""
	if evt.Media == types.ChatPresenceMediaAudio {
		media = "audio"
	}
	a.hub.broadcast(eventTyping{
		Event:  "typing",
		Chat:   evt.Chat.String(),
		Sender: evt.Sender.String(),
		Name:   name,
		State:  string(evt.State),
		Media:  media,
	})
}

// addSystemMessage stores and broadcasts a synthetic group event line.
func (a *App) addSystemMessage(chat, id, text string, ts int64) {
	if chat == "" || id == "" || text == "" {
		return
	}
	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         id,
		Sender:     "system",
		SenderName: "system",
		TS:         ts,
		Text:       text,
		IsGroup:    true,
	}
	inserted, err := a.store.InsertMessage(m)
	if err != nil {
		log.Printf("system message %s: %v", chat, err)
		return
	}
	if !inserted {
		return
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	if c, err := a.store.Chat(chat); err == nil {
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
}

// recordGroupChanges turns live group notifications into system lines. The
// ID is derived from the event timestamp and change so a replayed
// notification cannot insert the same line twice.
func (a *App) recordGroupChanges(evt *events.GroupInfo) {
	chat := evt.JID.String()
	if chat == "" || !supportedChat(evt.JID) {
		return
	}
	ts := evt.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	base := ts.Unix()
	add := func(kind, text string) {
		a.addSystemMessage(chat, fmt.Sprintf("sys-%d-%s", base, kind), text, base)
	}
	for _, jid := range evt.Join {
		text := a.displayName(jid, "") + " joined"
		if evt.JoinReason == "invite" {
			text = a.displayName(jid, "") + " joined via invite link"
		}
		add("join-"+jid.User, text)
	}
	for _, jid := range evt.Leave {
		add("leave-"+jid.User, a.displayName(jid, "")+" left")
	}
	for _, jid := range evt.Promote {
		add("promote-"+jid.User, a.displayName(jid, "")+" is now an admin")
	}
	for _, jid := range evt.Demote {
		add("demote-"+jid.User, a.displayName(jid, "")+" is no longer an admin")
	}
	if evt.Name != nil && evt.Name.Name != "" {
		add("subject", "group subject changed: "+evt.Name.Name)
	}
	if evt.Topic != nil {
		if evt.Topic.TopicDeleted {
			add("topic", "group description removed")
		} else if evt.Topic.Topic != "" {
			add("topic", "group description changed")
		}
	}
	if evt.Locked != nil {
		if evt.Locked.IsLocked {
			add("locked", "only admins can edit group info")
		} else {
			add("locked", "all members can edit group info")
		}
	}
	if evt.Announce != nil {
		if evt.Announce.IsAnnounce {
			add("announce", "only admins can send messages")
		} else {
			add("announce", "all members can send messages")
		}
	}
	if evt.Ephemeral != nil {
		seconds := int64(0)
		if evt.Ephemeral.IsEphemeral {
			seconds = int64(evt.Ephemeral.DisappearingTimer)
			add("ephemeral", "disappearing messages set to "+
				formatTimer(evt.Ephemeral.DisappearingTimer))
		} else {
			add("ephemeral", "disappearing messages turned off")
		}
		a.applyChatExpiration(chat, seconds)
	}
	if evt.MembershipApprovalMode != nil {
		if evt.MembershipApprovalMode.IsJoinApprovalRequired {
			add("approval", "membership approval turned on")
		} else {
			add("approval", "membership approval turned off")
		}
	}
	if evt.NewInviteLink != nil {
		add("invite", "group invite link changed")
	}
	if evt.Delete != nil && evt.Delete.Deleted {
		add("delete", "group deleted")
	}
}

func formatTimer(seconds uint32) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

func (a *App) onMessage(evt *events.Message) {
	info := evt.Info
	if !supportedChat(info.Chat) {
		return
	}
	chat := info.Chat.String()
	if evt.IsEdit {
		a.applyEdit(evt)
		return
	}
	if pm := evt.Message.GetProtocolMessage(); pm != nil {
		switch pm.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			a.applyDelete(chat, pm.GetKey().GetID())
			return
		case waE2E.ProtocolMessage_EPHEMERAL_SETTING:
			a.applyEphemeralSetting(chat, int64(pm.GetEphemeralExpiration()))
			return
		}
	}
	if a.handleReaction(evt) {
		return
	}
	if keep := unwrapContent(evt.Message).GetKeepInChatMessage(); keep != nil {
		key := keep.GetKey()
		if key != nil && key.GetID() != "" {
			kept := keep.GetKeepType() == waE2E.KeepType_KEEP_FOR_ALL
			if _, err := a.store.SetMessageFlag(chat, key.GetID(), "kept", kept); err == nil {
				a.hub.broadcast(eventMessageChanged{
					Event: "message_changed", Chat: chat, ID: key.GetID(), Kind: "keep", On: kept,
				})
			}
		}
		return
	}
	viewOnce := evt.IsViewOnce || isViewOnce(evt.RawMessage)
	text := a.messageText(evt.Message)
	if viewOnce {
		text = viewOnceText(text)
	}
	mentionsMe := evt.IsGroupMentioned || a.mentionsMe(evt.Message)
	if text == unsupportedMessageText {
		log.Printf("unsupported incoming message: %s", unsupportedFields(evt.Message))
	}
	if text == "" {
		return
	}
	media := mediaRefFromMessage(evt.Message)
	if viewOnce {
		media = nil
	}
	expiration := messageExpiration(evt.Message)
	if expiration > 0 {
		a.applyChatExpiration(chat, expiration)
	}
	isGroup := info.IsGroup
	if isGroup {
		a.ensureGroup(chat)
	}
	sender := info.Sender.String()
	senderName := info.PushName
	bizName := ""
	if info.IsFromMe {
		sender = a.selfJID()
		senderName = "me"
	} else if senderName == "" {
		senderName = a.displayName(info.Sender, "")
	}
	if !info.IsFromMe && info.VerifiedName != nil && info.VerifiedName.Details != nil {
		if biz := info.VerifiedName.Details.GetVerifiedName(); biz != "" {
			senderName = biz
			bizName = biz
		}
	}
	if info.Chat.Server == types.NewsletterServer {
		sender = chat
		senderName = a.chatName(chat, "")
	}

	m := Message{
		Chat:       chat,
		ChatName:   a.chatName(chat, ""),
		ID:         info.ID,
		Sender:     sender,
		SenderName: senderName,
		TS:         info.Timestamp.Unix(),
		Text:       text,
		FromMe:     info.IsFromMe,
		IsGroup:    isGroup,
		MentionsMe: mentionsMe,
		ExpiresAt:  expiresAt(info.Timestamp.Unix(), expiration),
		Raw:        marshalRaw(evt.RawMessage),
	}
	if viewOnce {
		m.Raw = nil
	} else if m.Raw == nil {
		m.Raw = marshalRaw(evt.Message)
	}
	if m.ChatName == chat {
		m.ChatName = ""
	}
	if !isGroup && m.ChatName == "" && info.PushName != "" {
		m.ChatName = info.PushName
	}
	if bizName != "" && !isGroup {
		m.ChatName = bizName
	}
	if media != nil {
		m.MediaKind = media.Kind
		m.MediaMIME = media.MIME
		m.MediaName = media.Name
		m.MediaSize = int64(media.Size)
	}
	inserted, err := a.store.InsertMessage(m)
	if err != nil {
		log.Printf("store message: %v", err)
		return
	}
	if !inserted {
		// A placeholder resend or a second history blob can supply a better
		// representation of a message we stored earlier.
		if text != "" && text != unsupportedMessageText {
			_ = a.store.SetMessageText(chat, info.ID, text)
		}
		if media != nil && (evt.UnavailableRequestID != "" || !info.IsFromMe) {
			go a.downloadResyncMedia([]mediaDownloadJob{{chat: chat, id: info.ID, ref: media}})
		}
		return
	}
	if !info.IsFromMe {
		if err := a.store.AddUnread(chat, 1); err != nil {
			log.Printf("unread: %v", err)
		}
	}
	if stored, err := a.store.reactionTarget(chat, m.ID); err == nil {
		m.Reactions = stored.Reactions
	}
	if media == nil || info.IsFromMe || !a.queueDownload(m, media) {
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
	}
	if c, err := a.store.Chat(chat); err == nil {
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
}

func (a *App) ingestHistory(evt *events.HistorySync) {
	if evt.Data == nil {
		return
	}
	me := a.selfJID()
	pushNames := make(map[string]string)
	for _, p := range evt.Data.GetPushnames() {
		if p.GetID() != "" && p.GetPushname() != "" {
			pushNames[p.GetID()] = p.GetPushname()
		}
	}
	var syncWaiters []chan struct{}
	var batch []Message
	var mediaDownloads []mediaDownloadJob
	var revokes []revokeTarget
	unsupportedTypes := make(map[string]int)
	convs := evt.Data.GetConversations()
	for _, conv := range convs {
		id := conv.GetID()
		if id == "" {
			id = conv.GetNewJID()
		}
		jid, err := parseJID(id)
		if err != nil || !supportedChat(jid) {
			continue
		}
		chat := jid.String()
		var waiter chan struct{}
		if evt.Data.GetSyncType() == waHistorySync.HistorySync_ON_DEMAND {
			waiter = a.resyncWaiter(chat)
			if waiter != nil {
				syncWaiters = append(syncWaiters, waiter)
			}
		}
		name := conv.GetName()
		if name == "" {
			name = pushNames[chat]
		}
		if name == "" {
			name = a.chatName(chat, "")
		}
		isGroup := jid.Server == types.GroupServer
		kind := kindFor(jid)
		chatExpires := int64(0)
		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil || wm.GetKey() == nil {
				continue
			}
			a.ingestHistoryReactions(jid, wm)
			if wm.GetMessageStubType() == waWeb.WebMessageInfo_REVOKE {
				target := ""
				if pm := wm.GetMessage().GetProtocolMessage(); pm != nil {
					target = pm.GetKey().GetID()
				}
				if target == "" && len(wm.GetMessageStubParameters()) > 0 {
					target = wm.GetMessageStubParameters()[0]
				}
				if target != "" {
					revokes = append(revokes, revokeTarget{chat: chat, id: target})
				}
				continue
			}
			viewOnce := isViewOnce(wm.GetMessage())
			text := a.messageText(wm.GetMessage())
			if viewOnce {
				text = viewOnceText(text)
			}
			mentionsMe := isGroupMention(wm.GetMessage()) || a.mentionsMe(wm.GetMessage())
			isSystem := false
			if text == "" {
				text = historyStubText(wm.GetMessageStubType().String(),
					a.stubParams(wm.GetMessageStubParameters()))
				isSystem = text != ""
			}
			if text == unsupportedMessageText {
				unsupportedTypes[unsupportedFields(wm.GetMessage())]++
			}
			key := wm.GetKey()
			sender := key.GetParticipant()
			if sender == "" {
				sender = wm.GetParticipant()
			}
			if text == "" {
				if isGroup && !key.GetFromMe() && key.GetID() != "" {
					if participant, err := parseJID(sender); err == nil &&
						(participant.Server == types.DefaultUserServer || participant.Server == types.HiddenUserServer) {
						batch = append(batch, Message{Chat: chat, ID: key.GetID(), Sender: sender})
					}
				}
				continue
			}
			media := mediaRefFromMessage(wm.GetMessage())
			if viewOnce {
				media = nil
			}
			expiration := messageExpiration(wm.GetMessage())
			if expiration > 0 {
				chatExpires = expiration
			}
			raw := marshalRaw(wm.GetMessage())
			if viewOnce || isSystem {
				raw = nil
			}
			var mediaKind, mediaMIME, mediaName string
			var mediaSize int64
			if media != nil {
				mediaKind = media.Kind
				mediaMIME = media.MIME
				mediaName = media.Name
				mediaSize = int64(media.Size)
			}
			if sender == "" {
				sender = chat
			}
			senderName := wm.GetPushName()
			if biz := wm.GetVerifiedBizName(); biz != "" {
				senderName = biz
				if !isGroup {
					name = biz
				}
			}
			if key.GetFromMe() {
				sender = me
				senderName = "me"
			} else if senderName == "" {
				senderName = pushNames[sender]
			}
			if senderName == "" && !key.GetFromMe() && !(isGroup && sender == chat) {
				if sj, err := parseJID(sender); err == nil {
					senderName = a.displayName(sj, "")
				}
			}
			if isSystem {
				senderName = "system"
			}
			if jid.Server == types.NewsletterServer {
				sender = chat
				senderName = name
			}
			msgTS := unixFromWA(wm.GetMessageTimestamp())
			if waiter != nil && media != nil && key.GetID() != "" {
				mediaDownloads = append(mediaDownloads, mediaDownloadJob{
					chat: chat, id: key.GetID(), ref: media,
				})
			}
			batch = append(batch, Message{
				Chat:       chat,
				ChatName:   name,
				ID:         key.GetID(),
				Sender:     sender,
				SenderName: senderName,
				TS:         msgTS,
				Text:       text,
				FromMe:     key.GetFromMe(),
				IsGroup:    isGroup,
				MentionsMe: mentionsMe,
				ExpiresAt:  expiresAt(msgTS, expiration),
				MediaKind:  mediaKind,
				MediaMIME:  mediaMIME,
				MediaName:  mediaName,
				MediaSize:  mediaSize,
				Raw:        raw,
			})
		}
		_ = a.store.UpsertChat(Chat{
			JID:       chat,
			Name:      name,
			Kind:      kind,
			Unread:    int(conv.GetUnreadCount()),
			LastTS:    unixFromWA(conv.GetLastMsgTimestamp()),
			ExpiresIn: chatExpires,
		})
	}
	inserted, err := a.store.InsertBatch(batch)
	if err != nil {
		log.Printf("history insert: %v", err)
		return
	}
	for _, r := range revokes {
		if err := a.store.MarkDeleted(r.chat, r.id); err != nil {
			log.Printf("history revoke %s/%s: %v", r.chat, r.id, err)
		}
	}
	if len(unsupportedTypes) > 0 {
		log.Printf("unsupported message types in history: %v", unsupportedTypes)
	}
	if len(syncWaiters) > 0 {
		go func() {
			a.downloadResyncMedia(mediaDownloads)
			for _, waiter := range syncWaiters {
				select {
				case waiter <- struct{}{}:
				default:
				}
			}
		}()
	}
	a.hub.broadcast(eventSync{Event: "sync", Chats: len(convs), Messages: inserted})
	chats, err := a.store.ListChats(500)
	if err != nil {
		return
	}
	for _, c := range chats {
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
	go a.refreshChatNames()
}

func (a *App) displayName(jid types.JID, push string) string {
	if push != "" {
		return push
	}
	if jid.IsEmpty() {
		return ""
	}
	if a.cli != nil && jid != a.cli.Store.GetJID() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if jid.Server == types.HiddenUserServer {
			if pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
				return a.displayName(pn, "")
			}
		}
		info, err := a.cli.Store.Contacts.GetContact(ctx, jid)
		if err == nil && info.Found {
			if info.FullName != "" {
				return info.FullName
			}
			if info.PushName != "" {
				return info.PushName
			}
			if info.BusinessName != "" {
				return info.BusinessName
			}
			if info.FirstName != "" {
				return info.FirstName
			}
		}
	}
	return jid.User
}

const unsupportedMessageText = "[unsupported message]"
const maxRawMessageBytes = 256 << 10

func marshalRaw(msg *waE2E.Message) []byte {
	if msg == nil {
		return nil
	}
	raw, err := proto.Marshal(msg)
	if err == nil && len(raw) > maxRawMessageBytes {
		// Media thumbnails can push the serialized message over the cap,
		// which would drop the download keys entirely. The stored copy
		// only needs the media fields required to download later, so
		// retry once with thumbnails stripped.
		clone := proto.Clone(msg).(*waE2E.Message)
		stripThumbnails(unwrapContent(clone))
		raw, err = proto.Marshal(clone)
	}
	if err != nil || len(raw) == 0 || len(raw) > maxRawMessageBytes {
		return nil
	}
	return raw
}

func stripThumbnails(m *waE2E.Message) {
	if m == nil {
		return
	}
	if im := m.GetImageMessage(); im != nil {
		im.JPEGThumbnail = nil
	}
	if vm := m.GetVideoMessage(); vm != nil {
		vm.JPEGThumbnail = nil
	}
	if dm := m.GetDocumentMessage(); dm != nil {
		dm.JPEGThumbnail = nil
	}
	if sm := m.GetStickerMessage(); sm != nil {
		sm.PngThumbnail = nil
	}
	if pm := m.GetPtvMessage(); pm != nil {
		pm.JPEGThumbnail = nil
	}
}

func unsupportedFields(msg *waE2E.Message) string {
	m := unwrapContent(msg).ProtoReflect()
	var fields []string
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		fields = append(fields, string(fd.Name()))
		return true
	})
	if len(m.GetUnknown()) != 0 {
		fields = append(fields, "unknown fields")
	}
	if len(fields) == 0 {
		return "empty message"
	}
	return strings.Join(fields, ", ")
}

func unwrapContent(msg *waE2E.Message) *waE2E.Message {
	for range 8 {
		unwrapped := events.UnwrapMessage(msg)
		if child := unwrapped.GetAssociatedChildMessage().GetMessage(); child != nil {
			msg = child
		} else if unwrapped != msg {
			msg = unwrapped
		} else {
			break
		}
	}
	return msg
}

// messageText renders a message body, including a quoted reply prefix when
// the message carries one. Quote text is truncated so one reply cannot flood
// several lines of the chat buffer.
func (a *App) messageText(msg *waE2E.Message) string {
	text := extractText(msg)
	if text == "" {
		return ""
	}
	text = a.renderMentions(msg, text)
	if ci := messageContext(msg); ci != nil && ci.GetIsForwarded() {
		text = "[forwarded] " + text
	}
	ci := replyContext(msg)
	if ci == nil {
		return text
	}
	quoted := oneLine(extractText(ci.GetQuotedMessage()))
	if quoted == "" {
		quoted = "[message]"
	}
	if runes := []rune(quoted); len(runes) > 80 {
		quoted = string(runes[:80]) + "…"
	}
	from := ci.GetParticipant()
	if jid, err := parseJID(from); err == nil {
		if a != nil && a.cli != nil && jid == a.cli.Store.GetJID() {
			from = "me"
		} else if a != nil {
			if name := a.displayName(jid, ""); name != "" {
				from = name
			}
		}
	}
	if from == "" {
		return "[reply: " + quoted + "] " + text
	}
	return "[reply to " + from + ": " + quoted + "] " + text
}

// replyContext returns the context info of a message that quotes another one.
func replyContext(msg *waE2E.Message) *waE2E.ContextInfo {
	ci := messageContext(msg)
	if ci == nil {
		return nil
	}
	if ci.GetQuotedMessage() == nil && ci.GetStanzaID() == "" {
		return nil
	}
	return ci
}

// messageContext returns the context info carried by a message, whatever
// content type holds it.
func messageContext(msg *waE2E.Message) *waE2E.ContextInfo {
	m := unwrapContent(msg)
	if m == nil {
		return nil
	}
	switch {
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetContextInfo()
	case m.GetImageMessage() != nil:
		return m.GetImageMessage().GetContextInfo()
	case m.GetVideoMessage() != nil:
		return m.GetVideoMessage().GetContextInfo()
	case m.GetAudioMessage() != nil:
		return m.GetAudioMessage().GetContextInfo()
	case m.GetDocumentMessage() != nil:
		return m.GetDocumentMessage().GetContextInfo()
	case m.GetStickerMessage() != nil:
		return m.GetStickerMessage().GetContextInfo()
	case m.GetContactMessage() != nil:
		return m.GetContactMessage().GetContextInfo()
	case m.GetContactsArrayMessage() != nil:
		return m.GetContactsArrayMessage().GetContextInfo()
	case m.GetLocationMessage() != nil:
		return m.GetLocationMessage().GetContextInfo()
	case m.GetLiveLocationMessage() != nil:
		return m.GetLiveLocationMessage().GetContextInfo()
	case m.GetGroupInviteMessage() != nil:
		return m.GetGroupInviteMessage().GetContextInfo()
	case m.GetEventMessage() != nil:
		return m.GetEventMessage().GetContextInfo()
	case m.GetPollCreationMessage() != nil:
		return m.GetPollCreationMessage().GetContextInfo()
	case m.GetPollCreationMessageV2() != nil:
		return m.GetPollCreationMessageV2().GetContextInfo()
	case m.GetPollCreationMessageV3() != nil:
		return m.GetPollCreationMessageV3().GetContextInfo()
	}
	return nil
}

// renderMentions replaces @<jid-user> tokens with contact display names.
func (a *App) renderMentions(msg *waE2E.Message, text string) string {
	ci := messageContext(msg)
	if ci == nil {
		return text
	}
	for _, raw := range ci.GetMentionedJID() {
		jid, err := parseJID(raw)
		if err != nil || jid.User == "" {
			continue
		}
		name := a.displayName(jid, "")
		if name == "" || name == jid.User {
			continue
		}
		text = strings.ReplaceAll(text, "@"+jid.User, "@"+name)
	}
	return text
}

// mentionsMe reports whether the message explicitly mentions this account.
func (a *App) mentionsMe(msg *waE2E.Message) bool {
	ci := messageContext(msg)
	if ci == nil || a == nil {
		return false
	}
	self, err := parseJID(a.selfJID())
	if err != nil {
		return false
	}
	for _, raw := range ci.GetMentionedJID() {
		jid, err := parseJID(raw)
		if err != nil {
			continue
		}
		if jid.ToNonAD() == self.ToNonAD() {
			return true
		}
		if a.cli != nil && jid.Server == types.HiddenUserServer {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid)
			cancel()
			if err == nil && !pn.IsEmpty() && pn.ToNonAD() == self.ToNonAD() {
				return true
			}
		}
	}
	return false
}

func isGroupMention(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	return msg.GetGroupMentionedMessage().GetMessage() != nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func linkPreviewText(e *waE2E.ExtendedTextMessage) string {
	text := e.GetText()
	title := oneLine(firstNonEmpty(e.GetTitle(), e.GetDescription()))
	if title == "" || strings.Contains(text, title) {
		return text
	}
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:120]) + "…"
	}
	if text == "" {
		return "[link: " + title + "]"
	}
	return text + " [link: " + title + "]"
}

// stripLinkLabel removes the display-only preview suffix from stored text
// when the original protobuf is unavailable.
func stripLinkLabel(text string) string {
	if i := strings.LastIndex(text, " [link: "); i >= 0 &&
		strings.HasSuffix(text, "]") {
		return text[:i]
	}
	if strings.HasPrefix(text, "[link: ") && strings.HasSuffix(text, "]") {
		return ""
	}
	return text
}

func extractText(msg *waE2E.Message) string {
	m := unwrapContent(msg)
	if m == nil {
		return ""
	}
	if m.GetProtocolMessage() != nil || m.GetReactionMessage() != nil ||
		m.GetEncReactionMessage() != nil {
		return ""
	}
	if t := m.GetConversation(); t != "" {
		return t
	}
	if e := m.GetExtendedTextMessage(); e != nil {
		if text := linkPreviewText(e); text != "" {
			return text
		}
	}
	if m.GetMessageHistoryNotice() != nil {
		return "[chat history shared]"
	}
	if im := m.GetImageMessage(); im != nil {
		return mediaText("[image]", im.GetCaption())
	}
	if vm := m.GetVideoMessage(); vm != nil {
		return mediaText("[video]", vm.GetCaption())
	}
	if am := m.GetAudioMessage(); am != nil {
		if am.GetPTT() {
			return "[voice message]"
		}
		return "[audio]"
	}
	if dm := m.GetDocumentMessage(); dm != nil {
		label := "[document"
		if name := dm.GetFileName(); name != "" {
			label += ": " + name
		}
		label += "]"
		if dm.GetCaption() != "" {
			label += " " + dm.GetCaption()
		}
		return label
	}
	if m.GetStickerMessage() != nil {
		if m.GetStickerMessage().GetIsAnimated() {
			return "[animated sticker]"
		}
		return "[sticker]"
	}
	if al := m.GetAlbumMessage(); al != nil {
		images := int(al.GetExpectedImageCount())
		videos := int(al.GetExpectedVideoCount())
		photoSuffix := "s"
		if images == 1 {
			photoSuffix = ""
		}
		videoSuffix := "s"
		if videos == 1 {
			videoSuffix = ""
		}
		var parts []string
		if images > 0 {
			parts = append(parts, fmt.Sprintf("%d photo%s", images, photoSuffix))
		}
		if videos > 0 {
			parts = append(parts, fmt.Sprintf("%d video%s", videos, videoSuffix))
		}
		if len(parts) == 0 {
			return "[album]"
		}
		return "[album: " + strings.Join(parts, ", ") + "]"
	}
	if lm := m.GetLocationMessage(); lm != nil {
		label := "[location"
		if name := lm.GetName(); name != "" {
			label += ": " + name
		}
		if addr := lm.GetAddress(); addr != "" {
			if lm.GetName() == "" {
				label += ": "
			} else {
				label += " ("
			}
			label += addr
			if lm.GetName() != "" {
				label += ")"
			}
		}
		lat, lng := lm.GetDegreesLatitude(), lm.GetDegreesLongitude()
		if lat != 0 || lng != 0 {
			if lm.GetName() == "" && lm.GetAddress() == "" {
				label += ":"
			}
			label += fmt.Sprintf(" %.6f,%.6f %s", lat, lng, mapsLink(lat, lng))
		}
		return label + "]"
	}
	if cm := m.GetContactMessage(); cm != nil {
		label := "[contact: " + cm.GetDisplayName() + "]"
		if phone := vcardPhone(cm.GetVcard()); phone != "" {
			label = "[contact: " + cm.GetDisplayName() + " <" + phone + ">]"
		}
		return label
	}
	if ca := m.GetContactsArrayMessage(); ca != nil {
		names := make([]string, 0, 3)
		for i, c := range ca.GetContacts() {
			if i >= 3 {
				break
			}
			if c.GetDisplayName() != "" {
				names = append(names, c.GetDisplayName())
			}
		}
		label := "[contacts"
		if ca.GetDisplayName() != "" {
			label += ": " + ca.GetDisplayName()
		}
		if len(names) > 0 {
			if ca.GetDisplayName() != "" {
				label += " / "
			} else {
				label += ": "
			}
			label += strings.Join(names, ", ")
			if len(ca.GetContacts()) > len(names) {
				label += fmt.Sprintf(" +%d", len(ca.GetContacts())-len(names))
			}
		}
		return label + "]"
	}
	if ll := m.GetLiveLocationMessage(); ll != nil {
		label := "[live location]"
		if ll.GetCaption() != "" {
			label += " " + ll.GetCaption()
		}
		if ll.GetDegreesLatitude() != 0 || ll.GetDegreesLongitude() != 0 {
			label += fmt.Sprintf(" https://maps.google.com/?q=%.6f,%.6f",
				ll.GetDegreesLatitude(), ll.GetDegreesLongitude())
		}
		return label
	}
	if gi := m.GetGroupInviteMessage(); gi != nil {
		label := "[group invite: " + gi.GetGroupName() + "]"
		if gi.GetCaption() != "" {
			label += " " + gi.GetCaption()
		}
		return label
	}
	if ev := m.GetEventMessage(); ev != nil {
		return eventSummary(ev)
	}
	if pr := m.GetProductMessage(); pr != nil {
		p := pr.GetProduct()
		label := "[product"
		if p.GetTitle() != "" {
			label += ": " + p.GetTitle()
		}
		if price := formatAmount(p.GetPriceAmount1000(), p.GetCurrencyCode()); price != "" {
			label += " " + price
		}
		return label + "]"
	}
	if om := m.GetOrderMessage(); om != nil {
		label := fmt.Sprintf("[order: %s, %d item(s)",
			om.GetOrderTitle(), om.GetItemCount())
		if total := formatAmount(om.GetTotalAmount1000(), om.GetTotalCurrencyCode()); total != "" {
			label += ", " + total
		}
		return label + "]"
	}
	if m.GetInvoiceMessage() != nil {
		return "[invoice]"
	}
	if p := m.GetRequestPaymentMessage(); p != nil {
		label := "[payment request"
		if amount := formatAmount(int64(p.GetAmount1000()), p.GetCurrencyCodeIso4217()); amount != "" {
			label += ": " + amount
		}
		return label + "]"
	}
	if p := m.GetSendPaymentMessage(); p != nil {
		label := "[payment sent]"
		if note := extractText(p.GetNoteMessage()); note != "" {
			label += " " + note
		}
		return label
	}
	if m.GetDeclinePaymentRequestMessage() != nil {
		return "[payment declined]"
	}
	if m.GetCancelPaymentRequestMessage() != nil {
		return "[payment cancelled]"
	}
	if m.GetPaymentInviteMessage() != nil {
		return "[payment invite]"
	}
	if p := m.GetPaymentReminderMessage(); p != nil {
		label := "[payment reminder"
		if p.GetDescription() != "" {
			label += ": " + p.GetDescription()
		}
		if amount := moneyText(p.GetAmount()); amount != "" {
			label += " " + amount
		}
		return label + "]"
	}
	if p := m.GetSplitPaymentMessage(); p != nil {
		label := "[split payment"
		if p.GetDescription() != "" {
			label += ": " + p.GetDescription()
		}
		if amount := moneyText(p.GetTotalAmount()); amount != "" {
			label += " " + amount
		}
		return label + "]"
	}
	if m.GetSplitPaymentUpdateMessage() != nil {
		return "[split payment update]"
	}
	if p := m.GetPaymentDetailsMessage(); p != nil {
		label := "[payment"
		if amount := moneyText(p.GetAmount()); amount != "" {
			label += ": " + amount
		}
		who := firstNonEmpty(p.GetPayerName(), p.GetPayeeName())
		if who != "" {
			label += " " + who
		}
		return label + "]"
	}
	if cl := m.GetCallLogMesssage(); cl != nil {
		kind := "call"
		if cl.GetIsVideo() {
			kind = "video call"
		}
		return "[" + kind + "]"
	}
	if pr := m.GetPollResultSnapshotMessage(); pr != nil {
		return pollResults(pr)
	}
	if pr := m.GetPollResultSnapshotMessageV3(); pr != nil {
		return pollResults(pr)
	}
	if msg := m.GetCommentMessage(); msg != nil {
		if inner := extractText(msg.GetMessage()); inner != "" {
			return "[comment] " + inner
		}
		return "[comment]"
	}
	if m.GetPtvMessage() != nil {
		return mediaText("[video note]", m.GetPtvMessage().GetCaption())
	}
	if sp := m.GetStickerPackMessage(); sp != nil {
		return "[sticker pack: " + sp.GetName() + "]"
	}
	if m.GetMusicMessage() != nil {
		return "[music]"
	}
	if m.GetScheduledCallCreationMessage() != nil ||
		m.GetScheduledCallEditMessage() != nil {
		return "[scheduled call]"
	}
	if m.GetRequestPhoneNumberMessage() != nil {
		return "[contact request]"
	}
	if m.GetRequestLocationMessage() != nil {
		return "[location request]"
	}
	if m.GetKeepInChatMessage() != nil {
		return "[kept in chat]"
	}
	if m.GetPinInChatMessage() != nil {
		return "[pinned message]"
	}
	if p := m.GetPollCreationMessage(); p != nil {
		return pollSummary(p)
	}
	if p := m.GetPollCreationMessageV2(); p != nil {
		return pollSummary(p)
	}
	if p := m.GetPollCreationMessageV3(); p != nil {
		return pollSummary(p)
	}
	if p := m.GetPollCreationMessageV4(); p != nil {
		return extractText(p.GetMessage())
	}
	if p := m.GetPollCreationMessageV5(); p != nil {
		return pollSummary(p)
	}
	if p := m.GetPollCreationMessageV6(); p != nil {
		return pollSummary(p)
	}
	if m.GetPollUpdateMessage() != nil {
		return "[poll vote]"
	}
	if im := m.GetInteractiveMessage(); im != nil {
		text := firstNonEmpty(im.GetBody().GetText(),
			im.GetHeader().GetTitle(), im.GetFooter().GetText())
		if text != "" {
			return "[interactive] " + text
		}
		return "[interactive message]"
	}
	if ir := m.GetInteractiveResponseMessage(); ir != nil {
		if text := ir.GetBody().GetText(); text != "" {
			return "[interactive reply] " + text
		}
		return "[interactive reply]"
	}
	if bm := m.GetButtonsMessage(); bm != nil {
		text := firstNonEmpty(bm.GetContentText(), bm.GetFooterText())
		if text != "" {
			return "[buttons] " + text
		}
		return "[buttons]"
	}
	if br := m.GetButtonsResponseMessage(); br != nil {
		if text := br.GetSelectedDisplayText(); text != "" {
			return "[button reply] " + text
		}
		return "[button reply]"
	}
	if lm := m.GetListMessage(); lm != nil {
		text := firstNonEmpty(lm.GetTitle(), lm.GetDescription())
		if text != "" {
			return "[list] " + text
		}
		return "[list]"
	}
	if lr := m.GetListResponseMessage(); lr != nil {
		if text := lr.GetTitle(); text != "" {
			return "[list reply] " + text
		}
		return "[list reply]"
	}
	if tm := m.GetTemplateMessage(); tm != nil {
		if text := tm.GetHydratedTemplate().GetHydratedContentText(); text != "" {
			return "[template] " + text
		}
		return "[template]"
	}
	if tr := m.GetTemplateButtonReplyMessage(); tr != nil {
		if text := tr.GetSelectedDisplayText(); text != "" {
			return "[button reply] " + text
		}
		return "[button reply]"
	}
	if label := fallbackMessageLabel(m); label != "" {
		return label
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func pollSummary(p *waE2E.PollCreationMessage) string {
	label := "[poll] " + p.GetName()
	var options []string
	for i, o := range p.GetOptions() {
		if i >= 6 {
			break
		}
		if o.GetOptionName() != "" {
			options = append(options, o.GetOptionName())
		}
	}
	if len(options) > 0 {
		label += " (" + strings.Join(options, " / ") + ")"
	}
	return label
}

func pollResults(p *waE2E.PollResultSnapshotMessage) string {
	label := "[poll results: " + p.GetName() + "]"
	var votes []string
	for i, v := range p.GetPollVotes() {
		if i >= 6 {
			break
		}
		votes = append(votes, fmt.Sprintf("%s=%d", v.GetOptionName(),
			v.GetOptionVoteCount()))
	}
	if len(votes) > 0 {
		label += " " + strings.Join(votes, ", ")
	}
	return label
}

func eventSummary(ev *waE2E.EventMessage) string {
	label := "[event: " + ev.GetName()
	if ts := ev.GetStartTime(); ts > 0 {
		when := time.Unix(ts, 0)
		if ts > 1_000_000_000_000 {
			when = time.UnixMilli(ts)
		}
		label += " @ " + when.Local().Format("2006-01-02 15:04")
	}
	if loc := ev.GetLocation().GetName(); loc != "" {
		label += " @ " + loc
	}
	label += "]"
	if ev.GetIsCanceled() {
		return "[event cancelled: " + ev.GetName() + "]"
	}
	return label
}

func formatAmount(amount1000 int64, currency string) string {
	if amount1000 <= 0 {
		return ""
	}
	if currency == "" {
		return fmt.Sprintf("%.2f", float64(amount1000)/1000)
	}
	return fmt.Sprintf("%.2f %s", float64(amount1000)/1000, currency)
}

func moneyText(m *waE2E.Money) string {
	if m == nil || m.GetValue() == 0 {
		return ""
	}
	divisor := 1.0
	for range m.GetOffset() {
		divisor *= 10
	}
	amount := float64(m.GetValue()) / divisor
	if m.GetCurrencyCode() == "" {
		return fmt.Sprintf("%.2f", amount)
	}
	return fmt.Sprintf("%.2f %s", amount, m.GetCurrencyCode())
}

func isViewOnce(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	return msg.GetViewOnceMessage().GetMessage() != nil ||
		msg.GetViewOnceMessageV2().GetMessage() != nil ||
		msg.GetViewOnceMessageV2Extension().GetMessage() != nil
}

func viewOnceText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "[view once]"
	}
	if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		return "[view once " + text[1:]
	}
	return "[view once] " + text
}

func historyStubText(kind string, params []string) string {
	suffix := ""
	if len(params) > 0 {
		shown := params
		if len(shown) > 3 {
			shown = shown[:3]
		}
		suffix = ": " + strings.Join(shown, ", ")
	}
	switch kind {
	case "GROUP_CREATE", "GENERAL_CHAT_CREATE", "COMMUNITY_CREATE":
		return "group created" + suffix
	case "GROUP_CHANGE_SUBJECT", "COMMUNITY_PARENT_GROUP_SUBJECT_CHANGED":
		return "group subject changed" + suffix
	case "GROUP_CHANGE_ICON":
		return "group icon changed"
	case "GROUP_CHANGE_DESCRIPTION", "COMMUNITY_CHANGE_DESCRIPTION":
		return "group description changed"
	case "GROUP_CHANGE_INVITE_LINK":
		return "group invite link changed"
	case "GROUP_CHANGE_RESTRICT", "GROUP_CHANGE_ANNOUNCE",
		"GROUP_CHANGE_NO_FREQUENTLY_FORWARDED", "GROUP_CHANGE_RECENT_HISTORY_SHARING",
		"GROUP_MEMBER_SHARE_GROUP_HISTORY_MODE":
		return "group settings changed" + suffix
	case "GROUP_PARTICIPANT_ADD", "GROUP_PARTICIPANT_INVITE",
		"GROUP_PARTICIPANT_ADD_REQUEST_JOIN", "GROUP_PARTICIPANT_ACCEPT",
		"GROUP_V4_ADD_INVITE_SENT", "CAG_INVITE_AUTO_ADD", "CAG_INVITE_AUTO_JOINED":
		return "members added" + suffix
	case "GROUP_PARTICIPANT_REMOVE":
		return "members removed" + suffix
	case "GROUP_PARTICIPANT_PROMOTE", "COMMUNITY_PARTICIPANT_PROMOTE":
		return "members promoted" + suffix
	case "GROUP_PARTICIPANT_DEMOTE", "COMMUNITY_PARTICIPANT_DEMOTE":
		return "members demoted" + suffix
	case "GROUP_PARTICIPANT_LEAVE":
		return "member left" + suffix
	case "GROUP_PARTICIPANT_CHANGE_NUMBER", "CHANGE_NUMBER", "CHANGE_LID":
		return "member changed number" + suffix
	case "GROUP_DELETE", "COMMUNITY_PARENT_GROUP_DELETED":
		return "group deleted"
	case "GROUP_DEACTIVATED", "COMMUNITY_DEACTIVATE_SIBLING_GROUP":
		return "group deactivated"
	case "EPHEMERAL_SETTING", "DISAPPEARING_MODE", "CHANGE_EPHEMERAL_SETTING":
		return "disappearing messages changed" + suffix
	case "CALL_MISSED_VOICE":
		return "missed voice call"
	case "CALL_MISSED_VIDEO":
		return "missed video call"
	case "CALL_MISSED_GROUP_VOICE":
		return "missed group voice call"
	case "CALL_MISSED_GROUP_VIDEO":
		return "missed group video call"
	case "BROADCAST_CREATE":
		return "broadcast list created"
	case "BROADCAST_ADD":
		return "added to broadcast list" + suffix
	case "BROADCAST_REMOVE":
		return "removed from broadcast list" + suffix
	case "PINNED_MESSAGE_IN_CHAT":
		return "message pinned" + suffix
	case "BUSINESS_CHANGE_NAME", "BIZ_NAME_CHANGE":
		return "business name changed" + suffix
	}
	return ""
}

// fallbackMessageLabel names the first non-wrapper field still set on a
// message we don't understand, instead of printing "[unsupported message]".
func fallbackMessageLabel(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	var field string
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.Name() {
		case "messageContextInfo", "senderKeyDistributionMessage",
			"fastRatchetKeySenderKeyDistributionMessage", "deviceSentMessage":
			return true
		}
		field = string(fd.Name())
		return false
	})
	if field == "" {
		if len(m.ProtoReflect().GetUnknown()) > 0 {
			return "[message]"
		}
		return ""
	}
	field = strings.TrimSuffix(field, "Message")
	return "[" + field + "]"
}

func mediaText(label, caption string) string {
	if caption == "" {
		return label
	}
	return label + " " + caption
}

// WhatsApp mixes seconds and milliseconds depending on the payload.
func unixFromWA(v uint64) int64 {
	if v > 1_000_000_000_000 {
		return int64(v / 1000)
	}
	return int64(v)
}
