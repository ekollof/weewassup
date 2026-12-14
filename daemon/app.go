package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

type uploadKey struct {
	client *wsClient
	id     int64
}

type App struct {
	socketPath string
	stateDir   string
	mock       bool

	hub            *hub
	store          *Store
	dlSem          chan struct{}
	mediaEnabled   bool
	namesMu        sync.Mutex
	reactionsMu    sync.Mutex
	syncMu         sync.Mutex
	syncWait       map[string]chan struct{}
	contactMu      sync.Mutex
	contactsSynced bool

	newsletterMu     sync.Mutex
	newsletterGen    int
	newsletterQueued map[string]bool

	presenceMu   sync.Mutex
	presenceChat map[string]string
	presenceAt   map[string]time.Time
	presenceAuto int

	mediaMaxAgeDays int
	mediaMaxSizeMiB int64
	uploadsMu       sync.Mutex
	uploads         map[uploadKey]context.CancelFunc

	container *sqlstore.Container
	cli       *whatsmeow.Client
	cliMu     sync.Mutex // serializes connect / pair / logout

	mu                 sync.Mutex
	state              string
	me                 string
	qrCancel           context.CancelFunc
	groupName          map[string]string
	groupInfoLoaded    map[string]bool
	groupAnnouncements map[string]bool
	groupBusy          map[string]bool

	listener net.Listener
	closed   chan struct{}
	closeOne sync.Once
}

func NewApp(socketPath, stateDir string, mock bool) (*App, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	st, err := OpenStore(filepath.Join(stateDir, "history.db"))
	if err != nil {
		return nil, fmt.Errorf("open history store: %w", err)
	}
	a := &App{
		socketPath:         socketPath,
		stateDir:           stateDir,
		mock:               mock,
		hub:                newHub(),
		store:              st,
		dlSem:              make(chan struct{}, 2),
		mediaEnabled:       true,
		state:              "idle",
		groupName:          make(map[string]string),
		groupInfoLoaded:    make(map[string]bool),
		groupAnnouncements: make(map[string]bool),
		groupBusy:          make(map[string]bool),
		syncWait:           make(map[string]chan struct{}),
		newsletterQueued:   make(map[string]bool),
		presenceChat:       make(map[string]string),
		presenceAt:         make(map[string]time.Time),
		presenceAuto:       15,
		uploads:            make(map[uploadKey]context.CancelFunc),
		closed:             make(chan struct{}),
	}
	if mock {
		a.state = "connected"
		a.me = "mock@s.whatsapp.net"
		if err := a.seedMock(); err != nil {
			st.Close()
			return nil, err
		}
		return a, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		filepath.Join(stateDir, "store.db"))
	container, err := sqlstore.New(ctx, "sqlite3", dsn, waLog.Noop)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("open WhatsApp store: %w", err)
	}
	a.container = container
	if err := a.buildClient(ctx); err != nil {
		container.Close()
		st.Close()
		return nil, err
	}
	go a.refreshChatNames()
	return a, nil
}

func (a *App) buildClient(ctx context.Context) error {
	device, err := a.container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("load device: %w", err)
	}
	cli := whatsmeow.NewClient(device, waLog.Noop)
	cli.EmitAppStateEventsOnFullSync = true
	cli.AddEventHandler(a.handleEvent)
	a.cli = cli
	return nil
}

func defaultSocketPath(stateDir string) string {
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		return filepath.Join(rt, "weewassup", "weewassup.sock")
	}
	return filepath.Join(stateDir, "weewassup.sock")
}

func defaultStateDir() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "weewassup")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "weewassup")
	}
	return filepath.Join(home, ".local", "share", "weewassup")
}

func (a *App) Serve() error {
	dir := filepath.Dir(a.socketPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	if conn, err := net.DialTimeout("unix", a.socketPath, 300*time.Millisecond); err == nil {
		conn.Close()
		return fmt.Errorf("another weewassupd is already listening on %s", a.socketPath)
	} else if !errors.Is(err, syscall.ECONNREFUSED) {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check socket %s: %w", a.socketPath, err)
		}
	}
	if info, err := os.Lstat(a.socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("socket path %s exists and is not a socket", a.socketPath)
		}
		if err := os.Remove(a.socketPath); err != nil {
			return fmt.Errorf("remove stale socket %s: %w", a.socketPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect socket path %s: %w", a.socketPath, err)
	}
	ln, err := net.Listen("unix", a.socketPath)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if err := os.Chmod(a.socketPath, 0o600); err != nil {
		ln.Close()
		_ = os.Remove(a.socketPath)
		return fmt.Errorf("chmod socket: %w", err)
	}
	a.listener = ln
	log.Printf("listening on %s", a.socketPath)
	go a.runExpiryLoop()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-a.closed:
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			return err
		}
		log.Printf("plugin connected from %s", conn.RemoteAddr())
		a.hub.add(newWSClient(a, conn))
	}
}

func (a *App) Shutdown() {
	a.closeOne.Do(func() {
		log.Printf("shutting down")
		close(a.closed)
		if a.listener != nil {
			_ = a.listener.Close()
			_ = os.Remove(a.socketPath)
		}
		a.hub.shutdown()
		a.cancelQR()
		a.cliMu.Lock()
		if a.cli != nil {
			a.cli.Disconnect()
		}
		a.cliMu.Unlock()
		if a.container != nil {
			_ = a.container.Close()
		}
		if a.store != nil {
			_ = a.store.Close()
		}
	})
}

func (a *App) cancelQR() {
	a.mu.Lock()
	cancel := a.qrCancel
	a.qrCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) State() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

func (a *App) selfJID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.me
}

func (a *App) setState(state, me, reason string) {
	a.mu.Lock()
	if me == "" && state == a.state {
		a.mu.Unlock()
		return
	}
	a.state = state
	if me != "" {
		a.me = me
	} else {
		me = a.me
	}
	a.mu.Unlock()
	a.hub.broadcast(eventStatus{Event: "status", State: state, Me: me, Reason: reason})
	if state != "connected" {
		a.resetPresence()
	}
}

func (a *App) handle(c *wsClient, req request) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	resp := Response{ID: req.ID, Cmd: req.Cmd, OK: true}
	var err error
	switch req.Cmd {
	case "login":
		err = a.Login(ctx)
		resp.State = a.State()
		resp.Me = a.selfJID()
	case "reconnect":
		err = a.Reconnect(ctx)
		resp.State = a.State()
		resp.Me = a.selfJID()
	case "logout":
		err = a.Logout(ctx)
		resp.State = a.State()
	case "disconnect":
		a.Disconnect()
		resp.State = a.State()
	case "pair":
		err = a.Pair(ctx, req.Phone)
		resp.State = a.State()
	case "status":
		resp.State = a.State()
		resp.Me = a.selfJID()
		resp.ChatsCount, resp.MessagesCount = a.store.Stats()
	case "chats":
		resp.Chats, err = a.store.ListChats(500)
	case "history":
		resp.Chat = req.Chat
		if jid, parseErr := parseJID(req.Chat); parseErr == nil &&
			jid.Server == types.GroupServer {
			a.ensureGroup(req.Chat)
		}
		resp.Messages, err = a.history(req.Chat, req.Limit, req.Before)
	case "search":
		resp.Name = req.Text
		resp.Messages, err = a.Search(req.Text, req.Chat, req.Limit)
	case "send":
		resp.Chat = req.Chat
		err = a.Send(ctx, req.Chat, req.Text)
	case "reply":
		resp.Chat = req.Chat
		err = a.Reply(ctx, req.Chat, req.Text, req.MessageID, req.Sender)
	case "replytargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.ReplyTargets(req.Chat, req.Limit)
	case "ownmessages":
		resp.Chat = req.Chat
		resp.Messages, err = a.OwnMessages(req.Chat, req.Limit)
	case "edittargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.EditTargets(req.Chat, req.Limit)
	case "forwardtargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.ForwardTargets(req.Chat, req.Limit)
	case "pintargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.PinTargets(req.Chat, req.Limit)
	case "reactiontargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.PinTargets(req.Chat, req.Limit)
	case "pin", "unpin":
		resp.Chat = req.Chat
		err = a.PinMessage(ctx, req.Chat, req.MessageID, req.Cmd == "pin")
	case "forward":
		resp.Chat = req.Chat
		err = a.ForwardMessage(ctx, req.Chat, req.Source, req.MessageID)
	case "mediatargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.MediaTargets(req.Chat, req.Limit)
	case "download":
		resp.Chat = req.Chat
		err = a.DownloadMessage(ctx, req.Chat, req.MessageID)
	case "downloadmedia":
		resp.Chat = req.Chat
		err = a.DownloadChatMedia(ctx, req.Chat, req.Limit)
	case "edit":
		resp.Chat = req.Chat
		err = a.EditMessage(ctx, req.Chat, req.MessageID, req.Text)
	case "delete":
		resp.Chat = req.Chat
		err = a.DeleteMessage(ctx, req.Chat, req.MessageID)
	case "react", "unreact":
		resp.Chat = req.Chat
		emoji := req.Text
		if req.Cmd == "unreact" {
			emoji = ""
		} else if emoji == "" {
			err = fmt.Errorf("no emoji supplied")
			break
		}
		err = a.sendReaction(ctx, req.Chat, req.MessageID, emoji)
	case "upload":
		uctx, cancel := a.registerUpload(c, req.ID)
		err = a.Upload(uctx, req.Chat, req.Path, req.Caption,
			func(state string, percent int) {
				a.hub.broadcast(eventUploadProgress{
					Event: "upload_progress", ID: req.ID, Chat: req.Chat,
					State: state, Percent: percent, Path: req.Path,
				})
			})
		cancel()
		a.unregisterUpload(c, req.ID)
	case "upload_cancel":
		a.cancelUpload(c, req.UploadID)
	case "read":
		err = a.Read(ctx, req.Chat, req.MessageID, req.Sender, req.TS)
	case "typing":
		err = a.SendTyping(ctx, req.Chat, req.State)
	case "presence":
		a.SubscribePresence(ctx, req.Chat)
	case "create":
		resp.Chat, resp.Name, err = a.CreateGroup(ctx, req.Text, req.Participants)
	case "add", "remove", "promote", "demote":
		resp.Chat = req.Chat
		resp.Updated, err = a.UpdateGroup(ctx, req.Chat, req.Cmd, req.Participants)
	case "leave":
		resp.Chat = req.Chat
		err = a.LeaveGroup(ctx, req.Chat)
	case "members":
		resp.Chat = req.Chat
		resp.Members, err = a.GroupMembers(ctx, req.Chat)
	case "info":
		resp.Info, err = a.ChatInfo(ctx, req.Chat)
	case "contacts":
		resp.Contacts, err = a.Contacts(ctx)
	case "export":
		resp.Chat = req.Chat
		resp.Name, err = a.ExportChat(req.Chat, req.Format)
	case "syncstate":
		err = a.SyncChatState()
	case "expire":
		resp.Chat = req.Chat
		var seconds int64
		var label string
		seconds, label, err = a.SetExpiration(ctx, req.Chat, req.Text)
		resp.Updated = int(seconds)
		if err == nil {
			resp.Name = label
		}
	case "mute":
		resp.Chat = req.Chat
		resp.Name, err = a.SetMuted(ctx, req.Chat, true, req.Text)
	case "unmute":
		resp.Chat = req.Chat
		resp.Name, err = a.SetMuted(ctx, req.Chat, false, "")
	case "archive", "unarchive":
		resp.Chat = req.Chat
		err = a.SetArchived(ctx, req.Chat, req.Cmd == "archive")
	case "forget":
		resp.Chat = req.Chat
		err = a.ForgetChat(ctx, req.Chat)
	case "clear":
		resp.Chat = req.Chat
		err = a.ClearLocalChat(ctx, req.Chat)
	case "join":
		resp.Chat, err = a.JoinGroup(ctx, req.Text)
	case "invite":
		resp.Chat = req.Chat
		resp.Name, err = a.GroupInviteLink(ctx, req.Chat, req.Text == "reset")
	case "follow":
		resp.Chat, resp.Name, err = a.FollowNewsletter(ctx, req.Text)
	case "unfollow":
		resp.Chat, resp.Name, err = a.UnfollowNewsletter(ctx, req.Chat, req.Text)
	case "poll":
		resp.Chat = req.Chat
		err = a.CreatePoll(ctx, req.Chat, req.Text, req.Options, req.MaxSelections)
	case "polltargets":
		resp.Chat = req.Chat
		resp.Polls, err = a.PollTargets(req.Chat, req.Limit)
	case "vote":
		resp.Chat = req.Chat
		err = a.VotePoll(ctx, req.Chat, req.MessageID, req.Options)
	case "star", "unstar":
		resp.Chat = req.Chat
		err = a.SetStarred(ctx, req.Chat, req.MessageID, req.Cmd == "star")
	case "keep", "unkeep":
		resp.Chat = req.Chat
		err = a.SetKept(ctx, req.Chat, req.MessageID, req.Cmd == "keep")
	case "startargets", "keeptargets":
		resp.Chat = req.Chat
		resp.Messages, err = a.FlagTargets(req.Chat, req.Limit)
	case "starred":
		resp.Chat = req.Chat
		resp.Messages, err = a.Flagged(req.Chat, "starred", req.Limit)
	case "kept":
		resp.Chat = req.Chat
		resp.Messages, err = a.Flagged(req.Chat, "kept", req.Limit)
	case "pinchat", "unpinchat":
		resp.Chat = req.Chat
		err = a.SetChatPinned(ctx, req.Chat, req.Cmd == "pinchat")
	case "groupset":
		resp.Chat = req.Chat
		err = a.UpdateGroupSettings(ctx, req.Chat, req.State, req.Text)
	case "location":
		resp.Chat = req.Chat
		err = a.SendLocation(ctx, req.Chat, req.Lat, req.Lng, req.Text, req.Caption)
	case "contact":
		resp.Chat = req.Chat
		err = a.SendContact(ctx, req.Chat, req.Text, req.Phone)
	case "sticker":
		resp.Chat = req.Chat
		err = a.SendSticker(ctx, req.Chat, req.Path)
	case "version":
		resp.Version = version
	case "names":
		a.refreshVerifiedNames()
		resp.Updated = a.refreshChatNames()
	case "sender_names":
		a.refreshSenderNames()
	case "resync":
		err = a.Resync(ctx, req.Chat, req.Limit)
	case "reparse":
		resp.Chat = req.Chat
		resp.Updated, err = a.Reparse(req.Chat, req.Limit)
	case "ping":
	case "quit":
		c.writeJSON(resp)
		time.AfterFunc(150*time.Millisecond, a.Shutdown)
		return
	default:
		err = fmt.Errorf("unknown command %q", req.Cmd)
	}
	if err != nil {
		resp.OK = false
		resp.Error = err.Error()
		log.Printf("%s: %v", req.Cmd, err)
	}
	c.writeJSON(resp)
}

func (a *App) resyncWaiter(chat string) chan struct{} {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	return a.syncWait[chat]
}

// Resync asks the primary phone for on-demand history around the newest
// stored message. The returned sync is ingested by ingestHistory, which also
// repairs missing group participants from the earlier blob.
func (a *App) Resync(ctx context.Context, chat string, count int) error {
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	jid, err := parseJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		if count <= 0 || count > 200 {
			count = 50
		}
		a.fetchNewsletter(ctx, jid, a.chatName(chat, ""), count, false)
		return nil
	}
	if count <= 0 || count > 200 {
		count = 50
	}
	latest, err := a.store.LatestHistoryAnchor(chat)
	if err != nil {
		return fmt.Errorf("no local message to anchor on: %w", err)
	}
	ch := make(chan struct{}, 1)
	a.syncMu.Lock()
	if a.syncWait[chat] != nil {
		a.syncMu.Unlock()
		return fmt.Errorf("history resync already in progress")
	}
	a.syncWait[chat] = ch
	a.syncMu.Unlock()
	defer func() {
		a.syncMu.Lock()
		delete(a.syncWait, chat)
		a.syncMu.Unlock()
	}()

	info := &types.MessageInfo{
		MessageSource: types.MessageSource{
			Chat:     jid,
			IsFromMe: latest.FromMe,
			IsGroup:  jid.Server == types.GroupServer,
		},
		ID:        types.MessageID(latest.ID),
		Timestamp: time.Unix(latest.TS, 0),
	}
	msg := a.cli.BuildHistorySyncRequest(info, count)
	requested := make(map[string]struct{})
	a.requestMessageCopies(ctx, jid, count, requested)
	if _, err := a.cli.SendPeerMessage(ctx, msg); err != nil {
		return err
	}
	select {
	case <-ch:
		a.requestMessageCopies(ctx, jid, count, requested)
		// Give placeholder responses and follow-up chunks a moment to land
		// before the plugin clears and reloads the visible history.
		time.Sleep(2 * time.Second)
		return nil
	case <-ctx.Done():
		return fmt.Errorf("timed out waiting for history sync")
	}
}

// Request individual copies for unreadable messages or uncached images.
func (a *App) requestMessageCopies(ctx context.Context, chat types.JID, count int, requested map[string]struct{}) {
	if len(requested) >= count {
		return
	}
	messages, err := a.store.MessagesNeedingCopies(chat.String(), count, a.mediaEnabled)
	if err != nil {
		return
	}
	var request *waE2E.Message
	var pending []string
	for _, m := range messages {
		if len(requested)+len(pending) >= count {
			break
		}
		if _, ok := requested[m.ID]; ok {
			continue
		}
		var sender types.JID
		if !m.FromMe {
			sender, err = parseJID(m.Sender)
			if err != nil || sender.Server == types.GroupServer {
				continue
			}
		}
		part := a.cli.BuildUnavailableMessageRequest(chat, sender, m.ID)
		pending = append(pending, m.ID)
		if request == nil {
			request = part
			continue
		}
		target := request.GetProtocolMessage().GetPeerDataOperationRequestMessage()
		extra := part.GetProtocolMessage().GetPeerDataOperationRequestMessage()
		target.PlaceholderMessageResendRequest = append(
			target.PlaceholderMessageResendRequest, extra.PlaceholderMessageResendRequest...)
	}
	if request != nil {
		for _, id := range pending {
			requested[id] = struct{}{}
		}
		if _, err := a.cli.SendPeerMessage(ctx, request); err != nil {
			log.Printf("failed to request message copies")
		}
	}
}

// Reparse re-runs the current text parser over stored raw protobufs. This
// retroactively applies parser improvements to history already on disk.
func (a *App) Reparse(chat string, limit int) (int, error) {
	messages, err := a.store.RawMessages(chat, limit)
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, stored := range messages {
		var msg waE2E.Message
		if err := proto.Unmarshal(stored.Raw, &msg); err != nil {
			continue
		}
		text := a.messageText(&msg)
		if text == "" || text == stored.Text || text == unsupportedMessageText {
			continue
		}
		if err := a.store.SetMessageTextForce(stored.Chat, stored.ID, text,
			a.mentionsMe(&msg)); err != nil {
			continue
		}
		updated++
	}
	return updated, nil
}

// Search finds local messages, optionally limited to one chat.
func (a *App) Search(query, chat string, limit int) ([]Message, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("empty search query")
	}
	return a.store.SearchMessages(query, chat, limit)
}

func (a *App) history(chat string, limit int, before int64) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat given")
	}
	return a.store.Messages(chat, limit, before)
}

func (a *App) Disconnect() {
	a.cancelQR()
	a.cliMu.Lock()
	if a.cli != nil {
		a.cli.Disconnect()
	}
	a.cliMu.Unlock()
	a.setState("disconnected", "", "")
}

// refreshChatNames fills JID-only DM names from the whatsmeow contact store.
// History sync gives group names but often no DM display names.
func unresolvedChatName(name, jid string) bool {
	if name == "" || name == jid {
		return true
	}
	for _, r := range name {
		if unicode.IsLetter(r) {
			return false
		}
		if r > 127 && !unicode.IsSpace(r) && !unicode.IsPunct(r) {
			return false
		}
	}
	return true
}

func (a *App) refreshChatNames() int {
	if a.cli == nil || a.mock {
		return 0
	}
	a.namesMu.Lock()
	defer a.namesMu.Unlock()
	updated := 0
	chats, err := a.store.ListChats(2000)
	if err != nil {
		return 0
	}
	for _, c := range chats {
		if !unresolvedChatName(c.Name, c.JID) {
			continue
		}
		jid, err := parseJID(c.JID)
		if err != nil || jid.Server == types.GroupServer ||
			jid.Server == types.NewsletterServer {
			continue
		}
		name := a.displayName(jid, "")
		if name == "" || name == c.JID || name == jid.User {
			continue
		}
		if err := a.store.SetChatName(c.JID, name); err != nil {
			log.Printf("set chat name %s: %v", c.JID, err)
			continue
		}
		c.Name = name
		updated++
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
	a.refreshSenderNames()
	a.mergeLIDChats()
	return updated
}

// refreshSenderNames resolves LID senders to their phone/contact names and
// rewrites stored message prefixes. Existing WeeChat lines are patched by the
// plugin from the sender_names event.
func (a *App) refreshSenderNames() {
	if a.cli == nil || a.mock {
		return
	}
	senders, err := a.store.UnresolvedSenders()
	if err != nil {
		return
	}
	var names []senderName
	for _, sender := range senders {
		jid, err := parseJID(sender)
		if err != nil || jid.Server == types.GroupServer ||
			jid.Server == types.NewsletterServer {
			continue
		}
		name := a.displayName(jid, "")
		if name == "" || name == jid.User {
			continue
		}
		if err := a.store.SetSenderName(sender, name); err != nil {
			log.Printf("set sender name %s: %v", sender, err)
		}
		names = append(names, senderName{JID: sender, Name: name})
	}
	if len(names) > 0 {
		a.hub.broadcast(eventSenderNames{Event: "sender_names", Names: names})
	}
}

// syncContacts performs the app-state contact sync. WhatsApp keeps the
// address book names in the critical_unblock_low app state, not in history
// sync; without this, contacts saved on the phone stay as phone numbers.
func (a *App) syncContacts() {
	if a.cli == nil || a.mock {
		return
	}
	a.contactMu.Lock()
	if a.contactsSynced {
		a.contactMu.Unlock()
		return
	}
	a.contactsSynced = true
	a.contactMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	log.Printf("contact app-state sync: start")
	if err := a.cli.FetchAppState(ctx, appstate.WAPatchCriticalUnblockLow, true, false); err != nil {
		log.Printf("contact app-state sync: %v", err)
		a.contactMu.Lock()
		a.contactsSynced = false
		a.contactMu.Unlock()
		return
	}
	if all, err := a.cli.Store.Contacts.GetAllContacts(ctx); err == nil {
		log.Printf("contact app-state sync: %d contacts", len(all))
	}
	a.refreshVerifiedNames()
	a.refreshChatNames()
}

// refreshVerifiedNames asks the server for profiles of unresolved chats and
// senders. Regular users have no name there, but business accounts expose a
// verified name, which WhatsApp Web also shows.
func (a *App) refreshVerifiedNames() int {
	if a.cli == nil || a.mock {
		return 0
	}
	seen := make(map[string]struct{})
	var jids []types.JID
	add := func(s string) {
		jid, err := parseJID(s)
		if err != nil || jid.Server == types.GroupServer {
			return
		}
		if jid.Server == types.HiddenUserServer && a.cli != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid)
			cancel()
			if err == nil && !pn.IsEmpty() {
				jid = pn
			}
		}
		key := jid.ToNonAD().String()
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		jids = append(jids, jid)
	}
	if chats, err := a.store.ListChats(2000); err == nil {
		for _, c := range chats {
			if c.Name == "" || c.Name == c.JID {
				add(c.JID)
			}
		}
	}
	if senders, err := a.store.UnresolvedSenders(); err == nil {
		for _, s := range senders {
			add(s)
		}
	}
	if len(jids) == 0 {
		return 0
	}
	updated := 0
	for start := 0; start < len(jids); start += 20 {
		end := start + 20
		if end > len(jids) {
			end = len(jids)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		info, err := a.cli.GetUserInfo(ctx, jids[start:end])
		cancel()
		if err != nil {
			log.Printf("profile lookup: %v", err)
			continue
		}
		for jid, ui := range info {
			var name string
			if ui.VerifiedName != nil && ui.VerifiedName.Details != nil {
				name = ui.VerifiedName.Details.GetVerifiedName()
			}
			if name == "" {
				if ci, err := a.cli.Store.Contacts.GetContact(
					context.Background(), jid); err == nil {
					name = ci.BusinessName
				}
			}
			if name == "" {
				continue
			}
			if err := a.store.SetChatName(jid.String(), name); err == nil {
				updated++
			}
			_ = a.store.SetSenderName(jid.String(), name)
		}
	}
	if updated > 0 {
		log.Printf("profile lookup: %d verified names", updated)
	}
	return updated
}

func (a *App) chatName(jid, fallback string) string {
	a.mu.Lock()
	name := a.groupName[jid]
	a.mu.Unlock()
	if name != "" {
		return name
	}
	if fallback != "" {
		return fallback
	}
	if c, _ := a.store.Chat(jid); c.Name != "" && c.Name != jid {
		return c.Name
	}
	if parsed, err := parseJID(jid); err == nil &&
		parsed.Server != types.GroupServer {
		if resolved := a.displayName(parsed, ""); resolved != "" &&
			resolved != parsed.User {
			return resolved
		}
	}
	return jid
}

func (a *App) rememberGroup(jid, name string) {
	if jid == "" || name == "" {
		return
	}
	a.mu.Lock()
	changed := a.groupName[jid] != name
	a.groupName[jid] = name
	a.mu.Unlock()
	if changed {
		_ = a.store.SetChatName(jid, name)
		a.hub.broadcast(eventChat{Event: "chat", Chat: Chat{JID: jid, Name: name, Kind: "group"}})
	}
}

// ensureGroup fetches participant metadata once in the background. It never
// blocks the event handler.
func (a *App) ensureGroup(jid string) {
	if a.cli == nil {
		return
	}
	if !a.beginGroupInfoFetch(jid) {
		return
	}

	go func() {
		loaded := false
		defer func() {
			a.finishGroupInfoFetch(jid, loaded)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		parsed, err := parseJID(jid)
		if err != nil {
			return
		}
		info, err := a.cli.GetGroupInfo(ctx, parsed)
		if err != nil {
			log.Printf("group info %s: %v", jid, err)
			return
		}
		loaded = true
		a.mu.Lock()
		a.groupAnnouncements[jid] = info.IsAnnounce && info.IsDefaultSubGroup
		a.mu.Unlock()
		a.rememberGroup(jid, info.Name)
		seconds := int64(0)
		if info.IsEphemeral {
			seconds = int64(info.DisappearingTimer)
		}
		a.applyChatExpiration(jid, seconds)
		// GetGroupInfo also populates whatsmeow's LID-to-phone mappings for
		// participants. Revisit stored sender names now that those mappings
		// are available.
		a.refreshSenderNames()
	}()
}

func (a *App) beginGroupInfoFetch(jid string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.groupInfoLoaded[jid] || a.groupBusy[jid] {
		return false
	}
	a.groupBusy[jid] = true
	return true
}

func (a *App) finishGroupInfoFetch(jid string, loaded bool) {
	a.mu.Lock()
	delete(a.groupBusy, jid)
	if loaded {
		if a.groupInfoLoaded == nil {
			a.groupInfoLoaded = make(map[string]bool)
		}
		a.groupInfoLoaded[jid] = true
	}
	a.mu.Unlock()
}
