package main

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Message is one chat message as stored and as sent to the WeeChat plugin.
type Message struct {
	Chat       string `json:"chat"`
	ChatName   string `json:"chat_name,omitempty"`
	ID         string `json:"id"`
	Sender     string `json:"sender"`
	SenderName string `json:"sender_name,omitempty"`
	TS         int64  `json:"ts"`
	Text       string `json:"text"`
	FromMe     bool   `json:"from_me"`
	IsGroup    bool   `json:"is_group"`
	MentionsMe bool   `json:"mentions_me,omitempty"`
	Status     int    `json:"status,omitempty"`
	Reactions  string `json:"reactions,omitempty"`
	Starred    bool   `json:"starred,omitempty"`
	Kept       bool   `json:"kept,omitempty"`

	MediaKind string `json:"media_kind,omitempty"`
	MediaPath string `json:"media_path,omitempty"`
	MediaMIME string `json:"media_mime,omitempty"`
	MediaName string `json:"media_name,omitempty"`
	MediaSize int64  `json:"media_size,omitempty"`

	// ExpiresAt is a unix timestamp for disappearing messages; 0 means never.
	ExpiresAt int64 `json:"-"`

	// Raw is the serialized waE2E.Message for offline re-parsing. Not sent to
	// the plugin.
	Raw []byte `json:"-"`
}

// Chat is the persisted view of a conversation.
type Chat struct {
	JID       string `json:"jid"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Unread    int    `json:"unread"`
	LastTS    int64  `json:"last_ts"`
	NeedsSync bool   `json:"needs_sync,omitempty"`

	// ExpiresIn is the disappearing-message timer in seconds; 0 means off.
	ExpiresIn   int64  `json:"-"`
	Muted       bool   `json:"muted,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Description string `json:"description,omitempty"`
}

// Store keeps local message history. WhatsApp does not provide an API to
// re-download arbitrary old chat history, so this database (fed by history
// sync and live events) is the history source.
type Store struct {
	db *sql.DB
	mu sync.Mutex
}

func OpenStore(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS chats (
    jid     TEXT PRIMARY KEY,
    name    TEXT NOT NULL DEFAULT '',
    kind    TEXT NOT NULL DEFAULT 'dm',
    unread  INTEGER NOT NULL DEFAULT 0,
    last_ts INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
    chat        TEXT NOT NULL,
    id          TEXT NOT NULL,
    sender      TEXT NOT NULL DEFAULT '',
    sender_name TEXT NOT NULL DEFAULT '',
    ts          INTEGER NOT NULL DEFAULT 0,
    text        TEXT NOT NULL DEFAULT '',
    from_me     INTEGER NOT NULL DEFAULT 0,
    is_group    INTEGER NOT NULL DEFAULT 0,
    raw_message BLOB,
    PRIMARY KEY (chat, id)
);
CREATE INDEX IF NOT EXISTS messages_chat_ts ON messages(chat, ts);
CREATE INDEX IF NOT EXISTS chats_last_ts ON chats(last_ts);
CREATE TABLE IF NOT EXISTS reactions (
    chat       TEXT NOT NULL,
    message_id TEXT NOT NULL,
    reactor    TEXT NOT NULL,
    emoji      TEXT NOT NULL,
    ts         INTEGER NOT NULL,
    PRIMARY KEY (chat, message_id, reactor)
);
`)
	if err != nil {
		return err
	}
	for _, col := range []struct {
		name string
		decl string
	}{
		{"media_kind", "TEXT NOT NULL DEFAULT ''"},
		{"media_path", "TEXT NOT NULL DEFAULT ''"},
		{"media_mime", "TEXT NOT NULL DEFAULT ''"},
		{"media_name", "TEXT NOT NULL DEFAULT ''"},
		{"media_size", "INTEGER NOT NULL DEFAULT 0"},
		{"mentions_me", "INTEGER NOT NULL DEFAULT 0"},
		{"status", "INTEGER NOT NULL DEFAULT 0"},
		{"starred", "INTEGER NOT NULL DEFAULT 0"},
		{"kept", "INTEGER NOT NULL DEFAULT 0"},
		{"expires_at", "INTEGER NOT NULL DEFAULT 0"},
		{"raw_message", "BLOB"},
	} {
		if err := s.ensureColumn("messages", col.name, col.decl); err != nil {
			return err
		}
	}
	if err := s.ensureColumn("chats", "expires_in", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("chats", "muted_until", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("chats", "archived", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("chats", "pinned", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("chats", "description", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return nil
}

func (s *Store) ensureColumn(table, column, decl string) error {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}

// InsertMessage stores one message. It returns false when the message was
// already known, which also deduplicates history sync vs. live echoes.
func (s *Store) InsertMessage(m Message) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.insertMessageTx(s.db, m)
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func (s *Store) insertMessageTx(ex execer, m Message) (bool, error) {
	res, err := ex.Exec(`
INSERT OR IGNORE INTO messages
    (chat, id, sender, sender_name, ts, text, from_me, is_group,
     media_kind, media_path, media_mime, media_name, media_size,
     mentions_me, status, starred, kept, expires_at, raw_message)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.Chat, m.ID, m.Sender, m.SenderName, m.TS, m.Text, boolInt(m.FromMe), boolInt(m.IsGroup),
		m.MediaKind, m.MediaPath, m.MediaMIME, m.MediaName, m.MediaSize,
		boolInt(m.MentionsMe), m.Status, boolInt(m.Starred), boolInt(m.Kept),
		m.ExpiresAt, m.Raw)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		if m.Text == "" || m.Text == unsupportedMessageText {
			_, err = ex.Exec(`
UPDATE messages SET raw_message = CASE WHEN length(?) > 0 THEN ? ELSE raw_message END
WHERE chat = ? AND id = ? AND length(raw_message) = 0`, m.Raw, m.Raw, m.Chat, m.ID)
			return false, err
		}
		_, err = ex.Exec(`
UPDATE messages
SET text = ?,
    media_kind = COALESCE(NULLIF(?, ''), media_kind),
    media_mime = COALESCE(NULLIF(?, ''), media_mime),
    media_name = COALESCE(NULLIF(?, ''), media_name),
    media_size = CASE WHEN media_path = '' AND ? > 0 THEN ? ELSE media_size END,
    mentions_me = MAX(mentions_me, ?),
    expires_at = MAX(expires_at, ?),
    status = MAX(status, ?),
    starred = MAX(starred, ?),
    kept = MAX(kept, ?),
    raw_message = CASE WHEN length(?) > 0 THEN ? ELSE raw_message END
WHERE chat = ? AND id = ? AND text = ?`,
			m.Text, m.MediaKind, m.MediaMIME, m.MediaName, m.MediaSize, m.MediaSize,
			boolInt(m.MentionsMe), m.ExpiresAt, m.Status, boolInt(m.Starred),
			boolInt(m.Kept), m.Raw, m.Raw, m.Chat,
			m.ID, unsupportedMessageText)
		return false, err
	}
	kind := "dm"
	if m.IsGroup {
		kind = "group"
	}
	_, err = ex.Exec(`
INSERT INTO chats (jid, name, kind, unread, last_ts)
VALUES (?, ?, ?, 0, ?)
ON CONFLICT(jid) DO UPDATE SET
    name = CASE WHEN excluded.name <> '' AND instr(excluded.name, '@') = 0
                THEN excluded.name ELSE chats.name END,
    kind = excluded.kind,
    last_ts = MAX(chats.last_ts, excluded.last_ts)`,
		m.Chat, m.ChatName, kind, m.TS)
	return true, err
}

// InsertBatch writes history-sync messages in one transaction.
func (s *Store) InsertBatch(msgs []Message) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	inserted := 0
	for _, m := range msgs {
		if m.Text != "" {
			ok, err := s.insertMessageTx(tx, m)
			if err != nil {
				tx.Rollback()
				return inserted, err
			}
			if ok {
				inserted++
				continue
			}
		}
		// A bodyless entry can still identify the participant of a saved
		// group message. Update the existing row without inserting a line.
		_, err = tx.Exec(`
UPDATE messages
SET sender = CASE WHEN is_group = 1 AND sender = chat THEN ?1 ELSE sender END,
    sender_name = CASE WHEN ?2 <> '' THEN ?2
                       WHEN sender = chat AND ?1 <> chat AND
                            (sender_name = chat OR sender_name = substr(chat, 1, instr(chat, '@') - 1))
                       THEN '' ELSE sender_name END,
    text = CASE WHEN text = ?5 AND ?6 <> '' THEN ?6 ELSE text END,
    raw_message = CASE WHEN length(?7) > 0 THEN ?7 ELSE raw_message END
WHERE chat = ?3 AND id = ?4 AND ?1 <> ''
  AND ((is_group = 1 AND sender = chat AND ?1 <> chat)
       OR (sender = ?1 AND ?2 <> '' AND (sender_name = ''
           OR sender_name = substr(sender, 1, instr(sender, '@') - 1)
           OR (sender_name <> '' AND sender_name NOT GLOB '*[^0-9]*')))
       OR (text = ?5 AND ?6 <> ''))`,
			m.Sender, m.SenderName, m.Chat, m.ID, unsupportedMessageText,
			m.Text, m.Raw)
		if err != nil {
			tx.Rollback()
			return inserted, err
		}
	}
	return inserted, tx.Commit()
}

func (s *Store) UpsertChat(c Chat) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
INSERT INTO chats (jid, name, kind, unread, last_ts, expires_in)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(jid) DO UPDATE SET
    name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE chats.name END,
    kind = CASE WHEN excluded.kind <> '' THEN excluded.kind ELSE chats.kind END,
    unread = MAX(chats.unread, excluded.unread),
    last_ts = MAX(chats.last_ts, excluded.last_ts),
    expires_in = CASE WHEN excluded.expires_in > 0
                      THEN excluded.expires_in ELSE chats.expires_in END`,
		c.JID, c.Name, c.Kind, c.Unread, c.LastTS, c.ExpiresIn)
	return err
}

func (s *Store) AddUnread(jid string, n int) error {
	if n <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET unread = unread + ? WHERE jid = ?`, n, jid)
	return err
}

func (s *Store) ClearUnread(jid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET unread = 0 WHERE jid = ?`, jid)
	return err
}

const chatMutedSQL = `CASE WHEN muted_until = -1 OR
    muted_until > CAST(strftime('%s','now') AS INTEGER) THEN 1 ELSE 0 END`

func (s *Store) ListChats(limit int) ([]Chat, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := s.db.Query(`
SELECT jid, name, kind, unread, last_ts, `+chatMutedSQL+`, archived, pinned, description,
       kind = 'group' AND EXISTS(SELECT 1 FROM messages m WHERE m.chat = chats.jid
                 AND m.from_me = 0 AND m.sender = chats.jid)
   AND NOT EXISTS(SELECT 1 FROM messages m WHERE m.chat = chats.jid
                 AND m.from_me = 0 AND m.sender <> chats.jid)
FROM chats
ORDER BY pinned DESC, last_ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		var needs, muted, archived, pinned int
		if err := rows.Scan(&c.JID, &c.Name, &c.Kind, &c.Unread, &c.LastTS,
			&muted, &archived, &pinned, &c.Description, &needs); err != nil {
			return nil, err
		}
		c.NeedsSync = needs != 0
		c.Muted = muted != 0
		c.Archived = archived != 0
		c.Pinned = pinned != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Chat(jid string) (Chat, error) {
	var c Chat
	var needs int
	err := s.db.QueryRow(`
SELECT jid, name, kind, unread, last_ts, expires_in, `+chatMutedSQL+`, archived, pinned, description,
       kind = 'group' AND EXISTS(SELECT 1 FROM messages m WHERE m.chat = chats.jid
                 AND m.from_me = 0 AND m.sender = chats.jid)
   AND NOT EXISTS(SELECT 1 FROM messages m WHERE m.chat = chats.jid
                 AND m.from_me = 0 AND m.sender <> chats.jid)
FROM chats WHERE jid = ?`, jid).
		Scan(&c.JID, &c.Name, &c.Kind, &c.Unread, &c.LastTS, &c.ExpiresIn, &c.Muted, &c.Archived, &c.Pinned, &c.Description, &needs)
	c.NeedsSync = needs != 0
	if err == sql.ErrNoRows {
		return c, nil
	}
	return c, err
}

// DeleteChat removes all messages, reactions and the chat row.
func (s *Store) DeleteChat(jid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM reactions WHERE chat = ?`,
		`DELETE FROM messages WHERE chat = ?`,
		`DELETE FROM chats WHERE jid = ?`,
	} {
		if _, err := tx.Exec(query, jid); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// ClearChat removes messages but keeps the chat row with no unread messages.
func (s *Store) ClearChat(jid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, query := range []string{
		`DELETE FROM reactions WHERE chat = ?`,
		`DELETE FROM messages WHERE chat = ?`,
	} {
		if _, err := tx.Exec(query, jid); err != nil {
			tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`
UPDATE chats SET unread = 0, last_ts = 0 WHERE jid = ?`, jid); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// MessageContent returns the stored summary and raw protobuf for a message.
func (s *Store) MessageContent(chat, id string) (string, []byte, error) {
	var text string
	var raw []byte
	err := s.db.QueryRow(`
SELECT text, raw_message FROM messages
WHERE chat = ? AND id = ?
  AND (expires_at = 0 OR expires_at > CAST(strftime('%s','now') AS INTEGER))`,
		chat, id).Scan(&text, &raw)
	return text, raw, err
}

// SetChatExpiration stores the disappearing-message timer in seconds.
func (s *Store) SetChatExpiration(jid string, seconds int64) error {
	if jid == "" {
		return nil
	}
	if seconds < 0 {
		seconds = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET expires_in = ? WHERE jid = ?`, seconds, jid)
	return err
}

// SetChatMuted stores a mute end timestamp in seconds; -1 means forever and
// 0 means unmuted.
func (s *Store) SetChatMuted(jid string, until int64) error {
	if jid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET muted_until = ? WHERE jid = ?`, until, jid)
	return err
}

// SetChatArchived stores whether a chat is archived.
func (s *Store) SetChatArchived(jid string, archived bool) error {
	if jid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET archived = ? WHERE jid = ?`,
		boolInt(archived), jid)
	return err
}

// ExpiredMutes clears mutes whose time has passed and returns their chats.
func (s *Store) ExpiredMutes(now int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
SELECT jid FROM chats
WHERE muted_until > 0 AND muted_until <= ?`, now)
	if err != nil {
		return nil, err
	}
	var chats []string
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			rows.Close()
			return nil, err
		}
		chats = append(chats, jid)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(chats) == 0 {
		return nil, nil
	}
	if _, err := s.db.Exec(`
UPDATE chats SET muted_until = 0
WHERE muted_until > 0 AND muted_until <= ?`, now); err != nil {
		return nil, err
	}
	return chats, nil
}

// ChatExpiration returns the disappearing-message timer in seconds, or 0.
func (s *Store) ChatExpiration(jid string) int64 {
	var seconds int64
	_ = s.db.QueryRow(`SELECT expires_in FROM chats WHERE jid = ?`, jid).Scan(&seconds)
	return seconds
}

// ExpireMessages removes messages whose disappearing timer elapsed and
// returns the affected chats and media paths.
func (s *Store) ExpireMessages(now int64) ([]string, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
SELECT chat, media_path FROM messages
WHERE expires_at > 0 AND expires_at <= ?`, now)
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
	var chats, paths []string
	for rows.Next() {
		var chat, path string
		if err := rows.Scan(&chat, &path); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if !seen[chat] {
			seen[chat] = true
			chats = append(chats, chat)
		}
		if path != "" {
			paths = append(paths, path)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(`
DELETE FROM reactions
WHERE EXISTS (
    SELECT 1 FROM messages m
    WHERE m.chat = reactions.chat AND m.id = reactions.message_id
      AND m.expires_at > 0 AND m.expires_at <= ?
)`, now); err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	if _, err := tx.Exec(`
DELETE FROM messages WHERE expires_at > 0 AND expires_at <= ?`, now); err != nil {
		tx.Rollback()
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return chats, paths, nil
}

// SearchMessages finds messages containing query, optionally restricted to a
// chat, newest first. Expired disappearing messages are excluded.
func (s *Store) SearchMessages(query, chat string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	query = strings.ReplaceAll(query, `\`, `\\`)
	query = strings.ReplaceAll(query, `%`, `\%`)
	query = strings.ReplaceAll(query, `_`, `\_`)
	sql := `
SELECT m.chat, COALESCE(c.name, ''), m.id, m.sender, m.sender_name,
       m.ts, m.text, m.from_me, m.is_group, m.starred, m.kept
FROM messages m LEFT JOIN chats c ON c.jid = m.chat
WHERE m.text LIKE ? ESCAPE '\'
  AND (m.expires_at = 0 OR
       m.expires_at > CAST(strftime('%s','now') AS INTEGER))`
	args := []any{"%" + query + "%"}
	if chat != "" {
		sql += ` AND m.chat = ?`
		args = append(args, chat)
	}
	sql += ` ORDER BY m.ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, isGroup, starred, kept int
		if err := rows.Scan(&m.Chat, &m.ChatName, &m.ID, &m.Sender,
			&m.SenderName, &m.TS, &m.Text, &fromMe, &isGroup, &starred, &kept); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		m.IsGroup = isGroup != 0
		m.Starred = starred != 0
		m.Kept = kept != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// MessageEditContent returns the fields needed to edit a stored message.
func (s *Store) MessageEditContent(chat, id string) (bool, string, string, []byte, error) {
	var fromMe int
	var text, mediaKind string
	var raw []byte
	err := s.db.QueryRow(`
SELECT from_me, text, media_kind, raw_message FROM messages
WHERE chat = ? AND id = ?
  AND (expires_at = 0 OR expires_at > CAST(strftime('%s','now') AS INTEGER))`,
		chat, id).Scan(&fromMe, &text, &mediaKind, &raw)
	return fromMe != 0, text, mediaKind, raw, err
}

// MessageForForward returns all fields needed to forward a stored message.
func (s *Store) MessageForForward(chat, id string) (Message, error) {
	m := Message{Chat: chat}
	var fromMe int
	err := s.db.QueryRow(`
SELECT id, sender, from_me, text, media_kind, media_path, media_mime,
       media_name, media_size, starred, kept, raw_message
FROM messages WHERE chat = ? AND id = ?
  AND (expires_at = 0 OR expires_at > CAST(strftime('%s','now') AS INTEGER))`,
		chat, id).Scan(&m.ID, &m.Sender, &fromMe, &m.Text, &m.MediaKind,
		&m.MediaPath, &m.MediaMIME, &m.MediaName, &m.MediaSize, &m.Starred,
		&m.Kept, &m.Raw)
	m.FromMe = fromMe != 0
	return m, err
}

// MessagesNeedingDownload returns media rows whose file is missing and whose
// raw protobuf can still provide download keys. When kinds is non-empty,
// only those media kinds are returned.
func (s *Store) MessagesNeedingDownload(chat string, limit int, kinds ...string) ([]Message, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	q := `
SELECT chat, id, sender, sender_name, ts, text, from_me, is_group,
       media_kind, media_path, media_mime, media_name, media_size, raw_message
FROM messages
WHERE chat = ? AND media_kind <> '' AND media_path = ''
  AND length(raw_message) > 0
  AND (expires_at = 0 OR expires_at > CAST(strftime('%s','now') AS INTEGER))`
	args := []any{chat}
	if len(kinds) > 0 {
		placeholders := make([]string, len(kinds))
		for i, kind := range kinds {
			placeholders[i] = "?"
			args = append(args, kind)
		}
		q += "\n  AND media_kind IN (" + strings.Join(placeholders, ", ") + ")"
	}
	q += "\nORDER BY ts DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, isGroup int
		if err := rows.Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.TS,
			&m.Text, &fromMe, &isGroup, &m.MediaKind, &m.MediaPath,
			&m.MediaMIME, &m.MediaName, &m.MediaSize, &m.Raw); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		m.IsGroup = isGroup != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

// AllMessages returns every stored message for a chat, oldest first.
func (s *Store) AllMessages(chat string) ([]Message, error) {
	rows, err := s.db.Query(`
SELECT chat, id, sender, sender_name, ts, text, from_me, is_group, starred, kept,
       media_kind, media_path, media_mime, media_name, media_size, `+
		reactionSummarySQL+`
FROM messages m WHERE chat = ?
  AND (m.expires_at = 0 OR
       m.expires_at > CAST(strftime('%s','now') AS INTEGER))
ORDER BY ts ASC, rowid ASC`, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, isGroup, starred, kept int
		if err := rows.Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.TS,
			&m.Text, &fromMe, &isGroup, &starred, &kept, &m.MediaKind, &m.MediaPath,
			&m.MediaMIME, &m.MediaName, &m.MediaSize, &m.Reactions); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		m.IsGroup = isGroup != 0
		m.Starred = starred != 0
		m.Kept = kept != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) SetChatName(jid, name string) error {
	if name == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET name = ? WHERE jid = ? AND name <> ?`, name, jid, name)
	return err
}

// Messages returns up to limit messages for chat, oldest first. When before
// is non-zero only messages with ts < before are returned.
func (s *Store) Messages(chat string, limit int, before int64) ([]Message, error) {
	return s.messages(chat, limit, before, false, false)
}

func (s *Store) MessagesNeedingCopies(chat string, limit int, downloadMedia bool) ([]Message, error) {
	return s.messages(chat, limit, 0, true, downloadMedia)
}

func (s *Store) messages(chat string, limit int, before int64, copiesOnly, downloadMedia bool) ([]Message, error) {
	if limit <= 0 || limit > 1000 {
		limit = 50
	}
	q := `SELECT chat, id, sender,
	             CASE WHEN is_group = 1 AND from_me = 0 AND sender = chat
	                       AND (sender_name = chat OR
	                            sender_name = substr(chat, 1, instr(chat, '@') - 1))
	                  THEN '' ELSE sender_name END,
	             ts, text, from_me, is_group, mentions_me, status, starred, kept, expires_at,
	             media_kind, media_path, media_mime, media_name, media_size, ` + reactionSummarySQL + `
	      FROM messages m WHERE chat = ?
	        AND (m.expires_at = 0 OR
	             m.expires_at > CAST(strftime('%s','now') AS INTEGER))`
	args := []any{chat}
	if copiesOnly {
		q += ` AND id <> '' AND (from_me = 1 OR (sender <> '' AND (is_group = 0 OR sender <> chat)))
		      AND (text = ? OR
		      (? AND media_kind = 'image' AND media_path = '' AND media_size <= ?))`
		args = append(args, unsupportedMessageText, downloadMedia, maxMediaBytes)
	}
	if before > 0 {
		q += ` AND ts < ?`
		args = append(args, before)
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, isGroup, mentionsMe, starred, kept int
		if err := rows.Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.TS,
			&m.Text, &fromMe, &isGroup, &mentionsMe, &m.Status, &starred, &kept, &m.ExpiresAt,
			&m.MediaKind, &m.MediaPath, &m.MediaMIME, &m.MediaName,
			&m.MediaSize, &m.Reactions); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		m.IsGroup = isGroup != 0
		m.MentionsMe = mentionsMe != 0
		m.Starred = starred != 0
		m.Kept = kept != 0
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Query was newest-first; callers print chronologically.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// SetSenderName rewrites stored display names for a sender.
func (s *Store) SetSenderName(sender, name string) error {
	if sender == "" || name == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages SET sender_name = ?
WHERE sender = ?
  AND (sender_name = '' OR sender_name = substr(sender, 1, instr(sender, '@') - 1)
       OR (sender_name <> '' AND sender_name NOT GLOB '*[^0-9]*'))`,
		name, sender)
	return err
}

// UnresolvedSenders lists distinct senders whose stored display name is
// still the JID user or empty.
func (s *Store) UnresolvedSenders() ([]string, error) {
	rows, err := s.db.Query(`
SELECT DISTINCT sender FROM messages
WHERE sender_name = ''
   OR sender_name = substr(sender, 1, instr(sender, '@') - 1)
   OR (sender_name <> '' AND sender_name NOT GLOB '*[^0-9]*')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sender string
		if err := rows.Scan(&sender); err != nil {
			return nil, err
		}
		out = append(out, sender)
	}
	return out, rows.Err()
}

func (s *Store) Stats() (chats int, messages int) {
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM chats`).Scan(&chats)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&messages)
	return
}

// LatestHistoryAnchor returns the newest known message that can anchor a history request.
func (s *Store) LatestHistoryAnchor(chat string) (Message, error) {
	var m Message
	var fromMe, isGroup int
	err := s.db.QueryRow(`
SELECT chat, id, sender, sender_name, ts, text, from_me, is_group,
       media_kind, media_path, media_mime, media_name, media_size
FROM messages WHERE chat = ? AND id <> '' AND text <> ?
  AND (expires_at = 0 OR expires_at > CAST(strftime('%s','now') AS INTEGER))
ORDER BY ts DESC LIMIT 1`, chat, unsupportedMessageText).
		Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.TS, &m.Text,
			&fromMe, &isGroup, &m.MediaKind, &m.MediaPath, &m.MediaMIME,
			&m.MediaName, &m.MediaSize)
	if err != nil {
		return m, err
	}
	m.FromMe = fromMe != 0
	m.IsGroup = isGroup != 0
	return m, nil
}

// SetMessageText replaces an unsupported placeholder after a placeholder
// resend supplies the real message.
func (s *Store) SetMessageText(chat, id, text string) error {
	if text == "" || text == unsupportedMessageText {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages SET text = ? WHERE chat = ? AND id = ? AND text = ?`,
		text, chat, id, unsupportedMessageText)
	return err
}

// RawMessages returns stored messages that have a serialized protobuf.
func (s *Store) RawMessages(chat string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT chat, id, text, raw_message FROM messages
	      WHERE raw_message IS NOT NULL AND length(raw_message) > 0
	        AND (expires_at = 0 OR
	             expires_at > CAST(strftime('%s','now') AS INTEGER))`
	args := []any{}
	if chat != "" {
		q += ` AND chat = ?`
		args = append(args, chat)
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.Chat, &m.ID, &m.Text, &m.Raw); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMessageTextForce replaces a stored summary with a freshly parsed one.
func (s *Store) SetMessageTextForce(chat, id, text string, mentions bool) error {
	if text == "" || text == unsupportedMessageText {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages SET text = ?, mentions_me = MAX(mentions_me, ?)
WHERE chat = ? AND id = ?`, text, boolInt(mentions), chat, id)
	return err
}

// SetMessageStatus advances a sent message to delivered/read. It returns true
// when the stored status changed.
func (s *Store) SetMessageStatus(chat, id string, status int) (bool, error) {
	if chat == "" || id == "" || status <= 0 {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`
UPDATE messages SET status = MAX(status, ?)
WHERE chat = ? AND id = ? AND from_me = 1 AND status < ?`,
		status, chat, id, status)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetMessageEdit replaces both the display text and the raw protobuf so a
// later reparse does not revert the edit to the original content.
func (s *Store) SetMessageEdit(chat, id, text string, raw []byte, mentions bool) error {
	if text == "" || text == unsupportedMessageText {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages SET text = ?, raw_message = ?, mentions_me = MAX(mentions_me, ?)
WHERE chat = ? AND id = ?`, text, raw, boolInt(mentions), chat, id)
	return err
}

// MarkDeleted turns a revoked message into a tombstone.
func (s *Store) MarkDeleted(chat, id string) error {
	if chat == "" || id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages
SET text = '[deleted]', media_kind = '', media_path = '', media_mime = '',
    media_name = '', media_size = 0, raw_message = NULL
WHERE chat = ? AND id = ?`, chat, id)
	return err
}

// SetMedia records a downloaded file for an existing message.
func (s *Store) SetMedia(chat, id, path, mime string, size int64, kind, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`
UPDATE messages SET media_path = ?, media_mime = ?, media_size = ?,
                    media_kind = ?, media_name = ?
WHERE chat = ? AND id = ?`,
		path, mime, size, kind, name, chat, id)
	return err
}

// SetChatPinned stores whether a chat is pinned to the top of chat lists.
func (s *Store) SetChatPinned(jid string, pinned bool) error {
	if jid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET pinned = ? WHERE jid = ?`,
		boolInt(pinned), jid)
	return err
}

// SetChatDescription stores a group's description/topic.
func (s *Store) SetChatDescription(jid, description string) error {
	if jid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE chats SET description = ? WHERE jid = ?`,
		description, jid)
	return err
}

// SetMessageFlag sets the starred or kept flag on one message. It returns
// true when the stored value changed.
func (s *Store) SetMessageFlag(chat, id, flag string, on bool) (bool, error) {
	if chat == "" || id == "" {
		return false, nil
	}
	col := "starred"
	if flag == "kept" {
		col = "kept"
	} else if flag != "starred" {
		return false, fmt.Errorf("unknown message flag %q", flag)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE messages SET `+col+` = ?
WHERE chat = ? AND id = ? AND `+col+` <> ?`,
		boolInt(on), chat, id, boolInt(on))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FlaggedMessages returns starred (or kept) messages, newest first within
// the optional chat restriction. An empty chat means all chats.
func (s *Store) FlaggedMessages(chat, flag string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	col := "starred"
	if flag == "kept" {
		col = "kept"
	} else if flag != "starred" {
		return nil, fmt.Errorf("unknown message flag %q", flag)
	}
	q := `SELECT chat, id, sender, sender_name, ts, text, from_me, is_group
	      FROM messages
	      WHERE ` + col + ` = 1
	        AND (expires_at = 0 OR
	             expires_at > CAST(strftime('%s','now') AS INTEGER))`
	args := []any{}
	if chat != "" {
		q += ` AND chat = ?`
		args = append(args, chat)
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, isGroup int
		if err := rows.Scan(&m.Chat, &m.ID, &m.Sender, &m.SenderName, &m.TS,
			&m.Text, &fromMe, &isGroup); err != nil {
			return nil, err
		}
		m.FromMe = fromMe != 0
		m.IsGroup = isGroup != 0
		if flag == "kept" {
			m.Kept = true
		} else {
			m.Starred = true
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// PruneMedia clears media_path for files that are too old or that exceed a
// total size cap, returning the file paths the caller should delete. Message
// rows and metadata are kept. Zero values disable each limit.
func (s *Store) PruneMedia(maxAgeDays int, maxMiB int64, now int64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var paths []string
	clear := func(chat, id, path string) {
		if _, err := s.db.Exec(`UPDATE messages SET media_path = ''
WHERE chat = ? AND id = ?`, chat, id); err == nil {
			paths = append(paths, path)
		}
	}
	if maxAgeDays > 0 {
		cutoff := now - int64(maxAgeDays)*24*60*60
		rows, err := s.db.Query(`
SELECT chat, id, media_path FROM messages
WHERE media_path <> '' AND ts < ? ORDER BY ts ASC`, cutoff)
		if err != nil {
			return nil, err
		}
		type row struct{ chat, id, path string }
		var old []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.chat, &r.id, &r.path); err != nil {
				rows.Close()
				return nil, err
			}
			old = append(old, r)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		for _, r := range old {
			clear(r.chat, r.id, r.path)
		}
	}
	if maxMiB > 0 {
		capBytes := maxMiB << 20
		for {
			var total int64
			if err := s.db.QueryRow(`
SELECT COALESCE(SUM(media_size), 0) FROM messages WHERE media_path <> ''`).
				Scan(&total); err != nil {
				return paths, err
			}
			if total <= capBytes {
				break
			}
			var chat, id, path string
			var size int64
			err := s.db.QueryRow(`
SELECT chat, id, media_path, media_size FROM messages
WHERE media_path <> '' ORDER BY ts ASC, rowid ASC LIMIT 1`).
				Scan(&chat, &id, &path, &size)
			if err == sql.ErrNoRows {
				break
			}
			if err != nil {
				return paths, err
			}
			clear(chat, id, path)
		}
	}
	return paths, nil
}

// MergeChatMessages moves every message and reaction from one chat into
// another (used to fold a @lid chat into its phone-number chat once the
// LID mapping is known), then deletes the source chat. Existing target
// rows win on message-ID conflicts. Returns messages moved.
func (s *Store) MergeChatMessages(from, to string) (int, error) {
	if from == "" || to == "" || from == to {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	cols := `chat, id, sender, sender_name, ts, text, from_me, is_group,
		media_kind, media_path, media_mime, media_name, media_size,
		mentions_me, status, starred, kept, expires_at, raw_message`
	res, err := tx.Exec(`
INSERT OR IGNORE INTO messages (`+cols+`)
SELECT ?, id, sender, sender_name, ts, text, from_me, is_group,
       media_kind, media_path, media_mime, media_name, media_size,
       mentions_me, status, starred, kept, expires_at, raw_message
FROM messages WHERE chat = ?`, to, from)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	moved, _ := res.RowsAffected()
	if _, err := tx.Exec(`
INSERT OR IGNORE INTO reactions (chat, message_id, reactor, emoji, ts)
SELECT ?, message_id, reactor, emoji, ts FROM reactions WHERE chat = ?`,
		to, from); err != nil {
		tx.Rollback()
		return 0, err
	}
	if _, err := tx.Exec(`
UPDATE chats SET
    unread = unread + COALESCE((SELECT unread FROM chats WHERE jid = ?), 0),
    last_ts = MAX(last_ts, COALESCE((SELECT last_ts FROM chats WHERE jid = ?), last_ts)),
    name = CASE WHEN name = '' OR name = jid
                THEN COALESCE((SELECT NULLIF(name, '') FROM chats WHERE jid = ?), name)
                ELSE name END
WHERE jid = ?`, from, from, from, to); err != nil {
		tx.Rollback()
		return 0, err
	}
	for _, q := range []string{
		`DELETE FROM reactions WHERE chat = ?`,
		`DELETE FROM messages WHERE chat = ?`,
		`DELETE FROM chats WHERE jid = ?`,
	} {
		if _, err := tx.Exec(q, from); err != nil {
			tx.Rollback()
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(moved), nil
}

// UpdateMessageMediaPath rewrites a media path that still points at the
// old value (used after moving files during a chat merge; rows that won
// an ID conflict keep their own path untouched).
func (s *Store) UpdateMessageMediaPath(chat, id, oldPath, newPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE messages SET media_path = ?
WHERE chat = ? AND id = ? AND media_path = ?`, newPath, chat, id, oldPath)
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
