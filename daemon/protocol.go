package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"net"
	"sync"
	"time"
)

type request struct {
	ID            int64    `json:"id"`
	Cmd           string   `json:"cmd"`
	Chat          string   `json:"chat,omitempty"`
	Text          string   `json:"text,omitempty"`
	Phone         string   `json:"phone,omitempty"`
	Path          string   `json:"path,omitempty"`
	Caption       string   `json:"caption,omitempty"`
	MessageID     string   `json:"message_id,omitempty"`
	Sender        string   `json:"sender,omitempty"`
	State         string   `json:"state,omitempty"`
	Source        string   `json:"source,omitempty"`
	TS            int64    `json:"ts,omitempty"`
	Limit         int      `json:"limit,omitempty"`
	Before        int64    `json:"before,omitempty"`
	Participants  []string `json:"participants,omitempty"`
	Options       []string `json:"options,omitempty"`
	MaxSelections int      `json:"max_selections,omitempty"`
	Lat           float64  `json:"lat,omitempty"`
	Lng           float64  `json:"lng,omitempty"`
	Format        string   `json:"format,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	UploadID      int64    `json:"upload_id,omitempty"`
}

type Response struct {
	ID            int64        `json:"id"`
	Cmd           string       `json:"cmd"`
	OK            bool         `json:"ok"`
	Error         string       `json:"error,omitempty"`
	State         string       `json:"state,omitempty"`
	Me            string       `json:"me,omitempty"`
	Chat          string       `json:"chat,omitempty"`
	Name          string       `json:"name,omitempty"`
	Version       string       `json:"version,omitempty"`
	Chats         []Chat       `json:"chats,omitempty"`
	Messages      []Message    `json:"messages,omitempty"`
	Polls         []PollTarget `json:"polls,omitempty"`
	ChatsCount    int          `json:"chats_count,omitempty"`
	MessagesCount int          `json:"messages_count,omitempty"`
	Updated       int          `json:"updated,omitempty"`
	Members       []Member     `json:"members,omitempty"`
	Contacts      []Contact    `json:"contacts,omitempty"`
	Info          *ChatInfo    `json:"info,omitempty"`
}

// PollTarget is a poll message plus its structured options for voting.
type PollTarget struct {
	Message
	Options       []string `json:"options"`
	PollName      string   `json:"poll_name,omitempty"`
	MaxSelections int      `json:"max_selections,omitempty"`
}

type Member struct {
	JID  string `json:"jid"`
	Name string `json:"name"`
	Role string `json:"role"`
	Me   bool   `json:"me,omitempty"`
}

type Contact struct {
	JID      string `json:"jid"`
	Name     string `json:"name"`
	Business bool   `json:"business,omitempty"`
}

type ChatInfo struct {
	JID         string `json:"jid"`
	Name        string `json:"name,omitempty"`
	Kind        string `json:"kind"`
	Unread      int    `json:"unread,omitempty"`
	LastTS      int64  `json:"last_ts,omitempty"`
	Muted       bool   `json:"muted,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Description string `json:"description,omitempty"`
	Expires     string `json:"expires,omitempty"`
	Members     int    `json:"members,omitempty"`
	Admins      int    `json:"admins,omitempty"`
	Announce    bool   `json:"announce,omitempty"`
	Locked      bool   `json:"locked,omitempty"`
}

type eventStatus struct {
	Event  string `json:"event"`
	State  string `json:"state"`
	Me     string `json:"me,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type eventQR struct {
	Event   string   `json:"event"`
	Lines   []string `json:"lines"`
	Expires int      `json:"expires,omitempty"`
}

type eventPairCode struct {
	Event string `json:"event"`
	Code  string `json:"code"`
}

type eventChat struct {
	Event string `json:"event"`
	Chat
}

type eventMessage struct {
	Event string `json:"event"`
	Message
}

type eventHistory struct {
	Event    string    `json:"event"`
	Chat     string    `json:"chat"`
	Messages []Message `json:"messages"`
}

type eventError struct {
	Event   string `json:"event"`
	Message string `json:"message"`
}

type eventMessageChanged struct {
	Event string `json:"event"`
	Chat  string `json:"chat"`
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	On    bool   `json:"on,omitempty"`
}

type eventUploadProgress struct {
	Event   string `json:"event"`
	ID      int64  `json:"upload_id"`
	Chat    string `json:"chat,omitempty"`
	State   string `json:"state"`
	Percent int    `json:"percent"`
	Path    string `json:"path,omitempty"`
}

type eventTyping struct {
	Event  string `json:"event"`
	Chat   string `json:"chat"`
	Sender string `json:"sender,omitempty"`
	Name   string `json:"name,omitempty"`
	State  string `json:"state"`
	Media  string `json:"media,omitempty"`
}

type eventPresence struct {
	Event       string `json:"event"`
	Chat        string `json:"chat"`
	Unavailable bool   `json:"unavailable"`
	LastSeen    int64  `json:"last_seen,omitempty"`
}

type eventChatDeleted struct {
	Event string `json:"event"`
	Chat  string `json:"chat"`
}

type eventChatCleared struct {
	Event string `json:"event"`
	Chat  string `json:"chat"`
}

type eventExpired struct {
	Event string   `json:"event"`
	Chats []string `json:"chats"`
}

type eventMessageStatus struct {
	Event  string `json:"event"`
	Chat   string `json:"chat"`
	ID     string `json:"id"`
	Status int    `json:"status"`
}

type eventSync struct {
	Event    string `json:"event"`
	Chats    int    `json:"chats"`
	Messages int    `json:"messages"`
}

type senderName struct {
	JID  string `json:"jid"`
	Name string `json:"name"`
}

type eventSenderNames struct {
	Event string       `json:"event"`
	Names []senderName `json:"names"`
}

type wsClient struct {
	app  *App
	conn net.Conn
	out  chan []byte
	done chan struct{}
	once sync.Once
}

func newWSClient(app *App, conn net.Conn) *wsClient {
	return &wsClient{
		app:  app,
		conn: conn,
		out:  make(chan []byte, 512),
		done: make(chan struct{}),
	}
}

func (c *wsClient) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

func (c *wsClient) writeJSON(v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		log.Printf("encode: %v", err)
		return
	}
	select {
	case c.out <- buf.Bytes():
	case <-c.done:
	default:
		// The plugin is not draining; drop the connection rather than
		// silently losing chat messages.
		log.Printf("client send queue full, closing")
		c.close()
	}
}

func (c *wsClient) writer() {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.out:
			_ = c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := c.conn.Write(b); err != nil {
				c.close()
				return
			}
		}
	}
}

func (c *wsClient) reader() {
	defer c.close()
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			c.writeJSON(Response{OK: false, Cmd: "parse", Error: "invalid JSON"})
			continue
		}
		go c.app.handle(c, req)
	}
}

type hub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
}

func newHub() *hub {
	return &hub{clients: make(map[*wsClient]struct{})}
}

func (h *hub) add(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	go c.writer()
	go func() {
		c.reader()
		h.remove(c)
	}()
}

func (h *hub) remove(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	c.close()
}

func (h *hub) broadcast(v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		log.Printf("encode event: %v", err)
		return
	}
	line := buf.Bytes()
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()
	for _, c := range clients {
		select {
		case c.out <- line:
		case <-c.done:
		default:
			log.Printf("client send queue full, closing")
			c.close()
		}
	}
}

func (h *hub) shutdown() {
	h.mu.Lock()
	clients := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
}
