package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// --- polls ---

func pollFromMessage(msg *waE2E.Message) (string, []string, int, bool) {
	m := unwrapContent(msg)
	if m == nil {
		return "", nil, 0, false
	}
	var p *waE2E.PollCreationMessage
	switch {
	case m.GetPollCreationMessage() != nil:
		p = m.GetPollCreationMessage()
	case m.GetPollCreationMessageV2() != nil:
		p = m.GetPollCreationMessageV2()
	case m.GetPollCreationMessageV3() != nil:
		p = m.GetPollCreationMessageV3()
	case m.GetPollCreationMessageV5() != nil:
		p = m.GetPollCreationMessageV5()
	case m.GetPollCreationMessageV6() != nil:
		p = m.GetPollCreationMessageV6()
	default:
		return "", nil, 0, false
	}
	var options []string
	for _, o := range p.GetOptions() {
		if o.GetOptionName() != "" {
			options = append(options, o.GetOptionName())
		}
	}
	max := int(p.GetSelectableOptionsCount())
	if max <= 0 {
		max = 1
	}
	return p.GetName(), options, max, true
}

func pollFromRaw(raw []byte) (string, []string, int, bool) {
	if len(raw) == 0 {
		return "", nil, 0, false
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(raw, &msg); err != nil {
		return "", nil, 0, false
	}
	return pollFromMessage(&msg)
}

// parsePollSummaryText recovers name/options from the "[poll] Name (a / b)"
// display text when no raw protobuf is stored.
func parsePollSummaryText(text string) (string, []string, bool) {
	if !strings.HasPrefix(text, "[poll] ") {
		return "", nil, false
	}
	rest := strings.TrimPrefix(text, "[poll] ")
	name := rest
	var options []string
	if i := strings.LastIndex(rest, " ("); i >= 0 && strings.HasSuffix(rest, ")") {
		name = rest[:i]
		inner := rest[i+2 : len(rest)-1]
		for _, o := range strings.Split(inner, " / ") {
			if o != "" {
				options = append(options, o)
			}
		}
	}
	return name, options, len(options) > 0
}

func cleanPollOptions(raw []string) ([]string, error) {
	var options []string
	seen := make(map[string]bool)
	for _, o := range raw {
		o = strings.TrimSpace(o)
		if o == "" || seen[o] {
			continue
		}
		seen[o] = true
		options = append(options, o)
	}
	if len(options) < 2 {
		return nil, fmt.Errorf("a poll needs at least two options")
	}
	if len(options) > 12 {
		return nil, fmt.Errorf("a poll supports at most 12 options")
	}
	return options, nil
}

func buildPollMessage(cli *whatsmeow.Client, name string, options []string, maxSelections int) *waE2E.Message {
	if cli != nil {
		return cli.BuildPollCreation(name, options, maxSelections)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	opts := make([]*waE2E.PollCreationMessage_Option, len(options))
	for i, o := range options {
		opts[i] = &waE2E.PollCreationMessage_Option{OptionName: proto.String(o)}
	}
	return &waE2E.Message{
		PollCreationMessage: &waE2E.PollCreationMessage{
			Name:                   proto.String(name),
			Options:                opts,
			SelectableOptionsCount: proto.Uint32(uint32(maxSelections)),
		},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: secret},
	}
}

// PollTargets returns recent polls in a chat with structured options.
func (a *App) PollTargets(chat string, limit int) ([]PollTarget, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	all, err := a.store.Messages(chat, 100, 0)
	if err != nil {
		return nil, err
	}
	var out []PollTarget
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		m := all[i]
		if !strings.HasPrefix(m.Text, "[poll]") || m.SenderName == "system" {
			continue
		}
		target := PollTarget{Message: m, MaxSelections: 1}
		full, ferr := a.store.MessageForForward(chat, m.ID)
		if ferr == nil && len(full.Raw) > 0 {
			if name, options, maxSel, ok := pollFromRaw(full.Raw); ok {
				target.PollName = name
				target.Options = options
				target.MaxSelections = maxSel
			}
		}
		if len(target.Options) == 0 {
			if name, options, ok := parsePollSummaryText(m.Text); ok {
				target.PollName = name
				target.Options = options
			}
		}
		if len(target.Options) == 0 {
			continue
		}
		out = append(out, target)
	}
	return out, nil
}

// CreatePoll sends a new poll to a chat.
func (a *App) CreatePoll(ctx context.Context, chat, name string, rawOptions []string, maxSelections int) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("empty poll question")
	}
	options, err := cleanPollOptions(rawOptions)
	if err != nil {
		return err
	}
	if maxSelections < 1 || maxSelections > len(options) {
		maxSelections = 1
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	var cli *whatsmeow.Client
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		cli = a.cli
	}
	msg := buildPollMessage(cli, name, options, maxSelections)
	expiration := a.chatExpiration(chat)
	now := time.Now().Unix()
	id := fmt.Sprintf("mock-%d", time.Now().UnixNano())
	if !a.mock {
		resp, err := a.cli.SendMessage(ctx, jid, msg)
		if err != nil {
			return err
		}
		id = string(resp.ID)
		if !resp.Timestamp.IsZero() {
			now = resp.Timestamp.Unix()
		}
	}
	m := Message{
		Chat: chat, ChatName: a.chatName(chat, ""), ID: id,
		Sender: a.selfJID(), SenderName: "me", TS: now,
		Text: a.messageText(msg), FromMe: true,
		IsGroup:   jid.Server == types.GroupServer,
		ExpiresAt: expiresAt(now, expiration),
		Raw:       marshalRaw(msg),
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	return nil
}

// VotePoll casts one poll vote. The plugin can repeat this for multi-select
// polls; each call replaces the previous vote on WhatsApp's side.
func (a *App) VotePoll(ctx context.Context, chat, pollID string, options []string) error {
	if chat == "" || pollID == "" {
		return fmt.Errorf("no poll selected")
	}
	var cleaned []string
	for _, o := range options {
		if o = strings.TrimSpace(o); o != "" {
			cleaned = append(cleaned, o)
		}
	}
	if len(cleaned) == 0 {
		return fmt.Errorf("no option selected")
	}
	options = cleaned
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	src, err := a.store.MessageForForward(chat, pollID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the poll is no longer stored")
	}
	if err != nil {
		return err
	}
	if a.mock {
		m := Message{
			Chat: chat, ChatName: a.chatName(chat, ""),
			ID:     fmt.Sprintf("mock-vote-%d", time.Now().UnixNano()),
			Sender: a.selfJID(), SenderName: "me", TS: time.Now().Unix(),
			Text:   "[poll vote: " + strings.Join(options, ", ") + "]",
			FromMe: true, IsGroup: jid.Server == types.GroupServer,
		}
		if _, err := a.store.InsertMessage(m); err != nil {
			return err
		}
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
		return nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	author := src.Sender
	if src.FromMe {
		author = a.selfJID()
	}
	authorJID, _ := parseJID(author)
	info := &types.MessageInfo{
		MessageSource: types.MessageSource{
			Chat: jid, Sender: authorJID, IsFromMe: src.FromMe,
			IsGroup: jid.Server == types.GroupServer,
		},
		ID: types.MessageID(pollID),
	}
	vote, err := a.cli.BuildPollVote(ctx, info, options)
	if err != nil {
		return err
	}
	_, err = a.cli.SendMessage(ctx, jid, vote)
	return err
}

// --- star / keep ---

func (a *App) messageFlagSender(chat, id string) (Message, types.JID, types.JID, error) {
	src, err := a.store.MessageForForward(chat, id)
	if err != nil {
		return src, types.EmptyJID, types.EmptyJID, err
	}
	target, err := parseRecipientJID(chat)
	if err != nil {
		return src, target, types.EmptyJID, err
	}
	sender := src.Sender
	if src.FromMe {
		sender = a.selfJID()
	}
	senderJID, _ := parseJID(sender)
	return src, target, senderJID, nil
}

// SetStarred stars or unstars a message through app state.
func (a *App) SetStarred(ctx context.Context, chat, id string, starred bool) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	src, target, sender, err := a.messageFlagSender(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		if err := a.cli.SendAppState(ctx,
			appstate.BuildStar(target, sender, types.MessageID(id), src.FromMe, starred)); err != nil {
			return err
		}
	}
	if _, err := a.store.SetMessageFlag(chat, id, "starred", starred); err != nil {
		return err
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: id, Kind: "star", On: starred,
	})
	return nil
}

// SetKept keeps or unkeeps a message in a disappearing chat.
func (a *App) SetKept(ctx context.Context, chat, id string, kept bool) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no message selected")
	}
	_, target, sender, err := a.messageFlagSender(chat, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the message is no longer stored")
	}
	if err != nil {
		return err
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		keepType := waE2E.KeepType_KEEP_FOR_ALL
		if !kept {
			keepType = waE2E.KeepType_UNDO_KEEP_FOR_ALL
		}
		msg := &waE2E.Message{KeepInChatMessage: &waE2E.KeepInChatMessage{
			Key:         a.cli.BuildMessageKey(target, sender, types.MessageID(id)),
			KeepType:    keepType.Enum(),
			TimestampMS: proto.Int64(time.Now().UnixMilli()),
		}}
		if _, err := a.cli.SendMessage(ctx, target, msg); err != nil {
			return err
		}
	}
	if _, err := a.store.SetMessageFlag(chat, id, "kept", kept); err != nil {
		return err
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: id, Kind: "keep", On: kept,
	})
	return nil
}

// FlagTargets returns recent messages for star/keep toggling pickers.
func (a *App) FlagTargets(chat string, limit int) ([]Message, error) {
	return a.PinTargets(chat, limit)
}

// Flagged returns starred or kept messages for listing pickers.
func (a *App) Flagged(chat, flag string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	return a.store.FlaggedMessages(chat, flag, limit)
}

func (a *App) applyStar(evt *events.Star) {
	if evt == nil {
		return
	}
	starred := false
	if evt.Action != nil {
		starred = evt.Action.GetStarred()
	}
	chat := evt.ChatJID.String()
	if _, err := a.store.SetMessageFlag(chat, evt.MessageID, "starred", starred); err != nil {
		logApplyError("star", err)
		return
	}
	a.hub.broadcast(eventMessageChanged{
		Event: "message_changed", Chat: chat, ID: evt.MessageID, Kind: "star", On: starred,
	})
}

func (a *App) applyPin(evt *events.Pin) {
	if evt == nil {
		return
	}
	pinned := false
	if evt.Action != nil {
		pinned = evt.Action.GetPinned()
	}
	chat := evt.JID.String()
	if err := a.store.SetChatPinned(chat, pinned); err != nil {
		logApplyError("pin", err)
		return
	}
	a.broadcastChat(chat)
}

func logApplyError(kind string, err error) {
	log.Printf("%s: %v", kind, err)
}

// --- pinned chats ---

// SetChatPinned pins or unpins a chat through app state.
func (a *App) SetChatPinned(ctx context.Context, chat string, pinned bool) error {
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		if err := a.cli.SendAppState(ctx, appstate.BuildPin(jid, pinned)); err != nil {
			return err
		}
	}
	if err := a.store.SetChatPinned(chat, pinned); err != nil {
		return err
	}
	a.broadcastChat(chat)
	return nil
}

// --- group settings ---

func parseBoolValue(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "true", "yes", "1":
		return true, nil
	case "off", "false", "no", "0":
		return false, nil
	default:
		return false, fmt.Errorf("use on or off")
	}
}

// UpdateGroupSettings changes one group setting: name, description, locked,
// announce or expire.
func (a *App) UpdateGroupSettings(ctx context.Context, chat, field, value string) error {
	jid, err := parseJID(chat)
	if err != nil {
		return err
	}
	if jid.Server != types.GroupServer {
		return fmt.Errorf("%s is not a group", chat)
	}
	field = strings.ToLower(strings.TrimSpace(field))
	switch field {
	case "name":
		value = strings.TrimSpace(value)
		if value == "" {
			return fmt.Errorf("empty group name")
		}
		if utf8.RuneCountInString(value) > maxGroupNameRunes {
			return fmt.Errorf("group name is limited to %d characters", maxGroupNameRunes)
		}
		if !a.mock {
			if a.cli == nil || !a.cli.IsLoggedIn() {
				return errNotPaired
			}
			if err := a.cli.SetGroupName(ctx, jid, value); err != nil {
				return err
			}
		}
		a.rememberGroup(chat, value)
	case "description", "topic":
		if !a.mock {
			if a.cli == nil || !a.cli.IsLoggedIn() {
				return errNotPaired
			}
			if err := a.cli.SetGroupDescription(ctx, jid, value); err != nil {
				return err
			}
		}
		if err := a.store.SetChatDescription(chat, value); err != nil {
			return err
		}
	case "locked":
		on, err := parseBoolValue(value)
		if err != nil {
			return err
		}
		if !a.mock {
			if a.cli == nil || !a.cli.IsLoggedIn() {
				return errNotPaired
			}
			if err := a.cli.SetGroupLocked(ctx, jid, on); err != nil {
				return err
			}
		}
		a.addSystemMessage(chat, systemID(time.Now().Unix(), "locked"),
			"group locked setting changed", time.Now().Unix())
	case "announce":
		on, err := parseBoolValue(value)
		if err != nil {
			return err
		}
		if !a.mock {
			if a.cli == nil || !a.cli.IsLoggedIn() {
				return errNotPaired
			}
			if err := a.cli.SetGroupAnnounce(ctx, jid, on); err != nil {
				return err
			}
		}
		a.addSystemMessage(chat, systemID(time.Now().Unix(), "announce"),
			"group announce setting changed", time.Now().Unix())
	case "photo":
		if err := a.setGroupPhoto(ctx, jid, chat, value); err != nil {
			return err
		}
	case "expire":
		_, _, err := a.SetExpiration(ctx, chat, value)
		return err
	default:
		return fmt.Errorf("unknown group setting %q (name, description, locked, announce, expire, photo)", field)
	}
	a.broadcastChat(chat)
	return nil
}

// setGroupPhoto sets or removes (empty value or "remove") the group photo
// from a local JPEG file.
func (a *App) setGroupPhoto(ctx context.Context, jid types.JID, chat, value string) error {
	value = strings.TrimSpace(value)
	remove := value == "" || strings.EqualFold(value, "remove")
	var data []byte
	if !remove {
		path := value
		if strings.HasPrefix(path, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, path[2:])
			}
		}
		st, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("group photo: %w", err)
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("group photo %s is not a regular file", path)
		}
		if st.Size() > 10<<20 {
			return fmt.Errorf("group photo is larger than 10 MiB")
		}
		data, err = os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
			return fmt.Errorf("group photo must be a JPEG file")
		}
	}
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		if _, err := a.cli.SetGroupPhoto(ctx, jid, data); err != nil {
			return err
		}
	}
	what := "group photo changed"
	if remove {
		what = "group photo removed"
	}
	a.addSystemMessage(chat, systemID(time.Now().Unix(), "photo"), what, time.Now().Unix())
	return nil
}

// --- location & contact ---

func mapsLink(lat, lng float64) string {
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%.6f&mlon=%.6f", lat, lng)
}

// SendLocation sends a static location pin.
func (a *App) SendLocation(ctx context.Context, chat string, lat, lng float64, name, address string) error {
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return fmt.Errorf("coordinates out of range")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	loc := &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(lat),
		DegreesLongitude: proto.Float64(lng),
	}
	if name != "" {
		loc.Name = proto.String(name)
	}
	if address != "" {
		loc.Address = proto.String(address)
	}
	msg := &waE2E.Message{LocationMessage: loc}
	return a.sendBuiltMessage(ctx, chat, jid, msg)
}

// vcardPhone extracts the first TEL value from a vCard.
func vcardPhone(vcard string) string {
	for _, line := range strings.Split(vcard, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(strings.ToUpper(line), "TEL") {
			if i := strings.Index(line, ":"); i >= 0 {
				return strings.TrimSpace(line[i+1:])
			}
		}
	}
	return ""
}

// SendContact sends a single contact card.
func (a *App) SendContact(ctx context.Context, chat, displayName, phone string) error {
	displayName = strings.TrimSpace(displayName)
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)
	if displayName == "" {
		return fmt.Errorf("empty contact name")
	}
	if digits == "" {
		return fmt.Errorf("empty phone number")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	vcard := fmt.Sprintf("BEGIN:VCARD\nVERSION:3.0\nFN:%s\nTEL;TYPE=CELL:+%s\nEND:VCARD",
		displayName, digits)
	msg := &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
		DisplayName: proto.String(displayName),
		Vcard:       proto.String(vcard),
	}}
	return a.sendBuiltMessage(ctx, chat, jid, msg)
}

// sendBuiltMessage sends a pre-built message and stores/broadcasts it.
func (a *App) sendBuiltMessage(ctx context.Context, chat string, jid types.JID, msg *waE2E.Message) error {
	now := time.Now().Unix()
	id := fmt.Sprintf("mock-%d", time.Now().UnixNano())
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		resp, err := a.cli.SendMessage(ctx, jid, msg)
		if err != nil {
			return err
		}
		id = string(resp.ID)
		if !resp.Timestamp.IsZero() {
			now = resp.Timestamp.Unix()
		}
	}
	expiration := a.chatExpiration(chat)
	m := Message{
		Chat: chat, ChatName: a.chatName(chat, ""), ID: id,
		Sender: a.selfJID(), SenderName: "me", TS: now,
		Text: a.messageText(msg), FromMe: true,
		IsGroup:   jid.Server == types.GroupServer,
		ExpiresAt: expiresAt(now, expiration),
		Raw:       marshalRaw(msg),
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	return nil
}

// --- sticker sending ---

func isAnimatedWebP(data []byte) bool {
	head := data
	if len(head) > 4096 {
		head = head[:4096]
	}
	return bytes.Contains(head, []byte("ANIM"))
}

// SendSticker uploads a WebP file and sends it as a sticker message.
func (a *App) SendSticker(ctx context.Context, chat, path string) error {
	if chat == "" || path == "" {
		return fmt.Errorf("no chat or file")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > maxMediaBytes {
		return fmt.Errorf("file is larger than %d MiB", maxMediaBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	id := fmt.Sprintf("mock-%d", time.Now().UnixNano())
	animated := isAnimatedWebP(data)
	if !a.mock {
		if a.cli == nil || !a.cli.IsLoggedIn() {
			return errNotPaired
		}
		up, err := a.cli.Upload(ctx, data, whatsmeow.MediaImage)
		if err != nil {
			return fmt.Errorf("upload: %w", err)
		}
		msg := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath),
			Mimetype:   proto.String("image/webp"),
			FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256,
			FileLength: proto.Uint64(up.FileLength), MediaKey: up.MediaKey,
			MediaKeyTimestamp: proto.Int64(now * 1000),
			Width:             proto.Uint32(512), Height: proto.Uint32(512),
			IsAnimated: proto.Bool(animated),
		}}
		resp, err := a.cli.SendMessage(ctx, jid, msg)
		if err != nil {
			return err
		}
		id = string(resp.ID)
		if !resp.Timestamp.IsZero() {
			now = resp.Timestamp.Unix()
		}
		m := Message{
			Chat: chat, ChatName: a.chatName(chat, ""), ID: id,
			Sender: a.selfJID(), SenderName: "me", TS: now,
			Text: a.messageText(msg), FromMe: true,
			IsGroup:   jid.Server == types.GroupServer,
			MediaKind: "sticker", MediaPath: path, MediaMIME: "image/webp",
			MediaName: filepathBase(path), MediaSize: int64(len(data)),
			Raw: marshalRaw(msg),
		}
		if _, err := a.store.InsertMessage(m); err != nil {
			return err
		}
		a.hub.broadcast(eventMessage{Event: "message", Message: m})
		return nil
	}
	text := "[sticker]"
	if animated {
		text = "[animated sticker]"
	}
	m := Message{
		Chat: chat, ChatName: a.chatName(chat, ""), ID: id,
		Sender: a.selfJID(), SenderName: "me", TS: now,
		Text: text, FromMe: true,
		IsGroup:   jid.Server == types.GroupServer,
		MediaKind: "sticker", MediaPath: path, MediaMIME: "image/webp",
		MediaName: filepathBase(path), MediaSize: int64(len(data)),
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	return nil
}

func filepathBase(path string) string {
	if i := strings.LastIndexAny(path, "/\\"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// parseLatLng parses "lat,lng" or "lat lng" text.
func parseLatLng(a, b string) (float64, float64, error) {
	if b == "" {
		parts := strings.FieldsFunc(a, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		})
		if len(parts) != 2 {
			return 0, 0, fmt.Errorf("use /cwassup location <lat> <lng> [name]")
		}
		a, b = parts[0], parts[1]
	}
	lat, err := strconv.ParseFloat(a, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid latitude %q", a)
	}
	lng, err := strconv.ParseFloat(b, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid longitude %q", b)
	}
	return lat, lng, nil
}
