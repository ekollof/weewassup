package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const maxMediaBytes = 100 << 20

// previewDownloadMaxBytes caps automatic history downloads: a video or
// document is only fetched eagerly when it is at most this large (larger
// files stay available via the manual download picker).
const previewDownloadMaxBytes = 32 << 20

type mediaRef struct {
	Kind     string
	MIME     string
	Name     string
	Caption  string
	Size     uint64
	Download whatsmeow.DownloadableMessage
}

type mediaDownloadJob struct {
	chat string
	id   string
	ref  *mediaRef
}

type eventMedia struct {
	Event string `json:"event"`
	Chat  string `json:"chat"`
	ID    string `json:"id"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	MIME  string `json:"mime,omitempty"`
	Name  string `json:"name,omitempty"`
	Size  int64  `json:"size,omitempty"`
}

func mediaRefFromMessage(msg *waE2E.Message) *mediaRef {
	m := unwrapContent(msg)
	if m == nil {
		return nil
	}
	if im := m.GetImageMessage(); im != nil {
		return &mediaRef{Kind: "image", MIME: im.GetMimetype(), Caption: im.GetCaption(),
			Size: im.GetFileLength(), Download: im}
	}
	if vm := m.GetVideoMessage(); vm != nil {
		return &mediaRef{Kind: "video", MIME: vm.GetMimetype(), Caption: vm.GetCaption(),
			Size: vm.GetFileLength(), Download: vm}
	}
	if am := m.GetAudioMessage(); am != nil {
		return &mediaRef{Kind: "audio", MIME: am.GetMimetype(),
			Size: am.GetFileLength(), Download: am}
	}
	if dm := m.GetDocumentMessage(); dm != nil {
		return &mediaRef{Kind: "document", MIME: dm.GetMimetype(),
			Name: dm.GetFileName(), Caption: dm.GetCaption(),
			Size: dm.GetFileLength(), Download: dm}
	}
	if sm := m.GetStickerMessage(); sm != nil {
		return &mediaRef{Kind: "sticker", MIME: sm.GetMimetype(),
			Size: sm.GetFileLength(), Download: sm}
	}
	return nil
}

func (a *App) queueDownload(message Message, ref *mediaRef) bool {
	chat, id := message.Chat, message.ID
	if !a.mediaEnabled {
		return false
	}
	if ref == nil || ref.Download == nil {
		return false
	}
	if ref.Size > maxMediaBytes {
		log.Printf("media %s/%s skipped: %d bytes over cap", chat, id, ref.Size)
		return false
	}
	select {
	case a.dlSem <- struct{}{}:
	default:
		log.Printf("media %s/%s skipped: download queue full", chat, id)
		return false
	}
	inline := ref.Kind == "image"
	go func() {
		defer func() { <-a.dlSem }()
		timeout := 10 * time.Minute
		if inline {
			timeout = 15 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		media := a.downloadMedia(ctx, chat, id, ref)
		if inline {
			if media != nil {
				message.MediaPath = media.Path
				message.MediaSize = media.Size
			}
			if stored, err := a.store.reactionTarget(chat, id); err == nil {
				message.Reactions = stored.Reactions
			}
			a.hub.broadcast(eventMessage{Event: "message", Message: message})
		} else if media != nil {
			a.hub.broadcast(media)
		}
	}()
	return inline
}

func (a *App) downloadResyncMedia(jobs []mediaDownloadJob) {
	if !a.mediaEnabled || len(jobs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	var downloads sync.WaitGroup
	defer func() {
		downloads.Wait()
		cancel()
	}()
	for _, job := range jobs {
		if job.ref == nil || job.ref.Download == nil {
			continue
		}
		if job.ref.Size > maxMediaBytes {
			log.Printf("media %s/%s skipped: %d bytes over cap",
				job.chat, job.id, job.ref.Size)
			continue
		}
		select {
		case a.dlSem <- struct{}{}:
		case <-a.closed:
			cancel()
			return
		case <-ctx.Done():
			return
		}
		downloads.Add(1)
		go func(job mediaDownloadJob) {
			defer downloads.Done()
			defer func() { <-a.dlSem }()
			a.downloadMedia(ctx, job.chat, job.id, job.ref)
		}(job)
	}
}

func (a *App) downloadMedia(ctx context.Context, chat, id string, ref *mediaRef) *eventMedia {
	if a.cli == nil {
		return nil
	}
	var cached string
	if err := a.store.db.QueryRowContext(ctx,
		"SELECT media_path FROM messages WHERE chat = ? AND id = ?", chat, id,
	).Scan(&cached); err == nil && cached != "" {
		if st, err := os.Stat(cached); err == nil && st.Mode().IsRegular() {
			return nil
		}
	}
	data, err := a.cli.Download(ctx, ref.Download)
	if err != nil {
		log.Printf("media download %s/%s: %v", chat, id, err)
		return nil
	}
	path, err := a.writeMedia(chat, id, ref, data)
	if err != nil {
		log.Printf("media write %s/%s: %v", chat, id, err)
		return nil
	}
	if err := a.store.SetMedia(chat, id, path, ref.MIME, int64(len(data)),
		ref.Kind, ref.Name); err != nil {
		log.Printf("media store %s/%s: %v", chat, id, err)
		return nil
	}
	return &eventMedia{
		Event: "media", Chat: chat, ID: id, Path: path, Kind: ref.Kind,
		MIME: ref.MIME, Name: ref.Name, Size: int64(len(data)),
	}
}

func (a *App) writeMedia(chat, id string, ref *mediaRef, data []byte) (string, error) {
	dir := filepath.Join(a.stateDir, "media", safeComponent(chat))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ext := mediaExtension(ref.MIME, ref.Name, ref.Kind)
	path := filepath.Join(dir, safeComponent(id)+ext)
	f, err := os.CreateTemp(dir, ".download-*.part")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return "", writeErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
}

func safeComponent(s string) string {
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 96 {
		out = out[:96]
	}
	if out == "" || out == "." || out == ".." {
		return "unknown"
	}
	return out
}

func mediaExtension(mimeType, name, kind string) string {
	if ext := filepath.Ext(name); ext != "" && len(ext) <= 8 {
		safe := true
		for _, r := range ext[1:] {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
				r >= '0' && r <= '9') {
				safe = false
				break
			}
		}
		if safe {
			return strings.ToLower(ext)
		}
	}
	switch strings.ToLower(strings.Split(mimeType, ";")[0]) {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "video/3gpp":
		return ".3gp"
	case "audio/ogg", "audio/ogg; codecs=opus":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4":
		return ".m4a"
	case "application/pdf":
		return ".pdf"
	}
	switch kind {
	case "image", "sticker":
		return ".jpg"
	case "video":
		return ".mp4"
	case "audio":
		return ".ogg"
	default:
		return ".bin"
	}
}

func guessMediaKind(name, mimeType string) string {
	mt := strings.ToLower(strings.Split(mimeType, ";")[0])
	switch {
	case strings.HasPrefix(mt, "image/"):
		return "image"
	case strings.HasPrefix(mt, "video/"):
		return "video"
	case strings.HasPrefix(mt, "audio/"):
		return "audio"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return "image"
	case ".mp4", ".mkv", ".mov", ".webm", ".3gp":
		return "video"
	case ".ogg", ".opus", ".mp3", ".m4a", ".wav", ".flac":
		return "audio"
	}
	return "document"
}

func mediaLabel(kind, name, caption string) string {
	switch kind {
	case "image":
		return strings.TrimSpace("[image] " + caption)
	case "video":
		return strings.TrimSpace("[video] " + caption)
	case "audio":
		return "[audio]"
	case "sticker":
		return "[sticker]"
	default:
		label := "[document"
		if name != "" {
			label += ": " + name
		}
		label += "]"
		if caption != "" {
			label += " " + caption
		}
		return label
	}
}

// Upload sends a local file to chat.
func uploadTypeFor(kind string) whatsmeow.MediaType {
	switch kind {
	case "image":
		return whatsmeow.MediaImage
	case "video":
		return whatsmeow.MediaVideo
	case "audio":
		return whatsmeow.MediaAudio
	default:
		return whatsmeow.MediaDocument
	}
}

// MediaTargets lists media rows that can be downloaded from stored keys.
func (a *App) MediaTargets(chat string, limit int) ([]Message, error) {
	if chat == "" {
		return nil, fmt.Errorf("no chat")
	}
	return a.store.MessagesNeedingDownload(chat, limit)
}

// DownloadMessage fetches one stored media message using its raw protobuf.
func (a *App) DownloadMessage(ctx context.Context, chat, id string) error {
	if chat == "" || id == "" {
		return fmt.Errorf("no media selected")
	}
	if !a.mediaEnabled {
		return fmt.Errorf("media downloads are disabled")
	}
	if a.mock {
		return fmt.Errorf("media downloads are not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	m, err := a.store.MessageForForward(chat, id)
	if err != nil {
		return fmt.Errorf("the media message is no longer stored")
	}
	if m.MediaKind == "" {
		return fmt.Errorf("not a media message")
	}
	if m.MediaPath != "" {
		return fmt.Errorf("media is already downloaded")
	}
	if len(m.Raw) == 0 {
		return fmt.Errorf("no media keys stored for this message")
	}
	var raw waE2E.Message
	if err := proto.Unmarshal(m.Raw, &raw); err != nil {
		return fmt.Errorf("invalid stored media message")
	}
	ref := mediaRefFromMessage(&raw)
	if ref == nil || ref.Download == nil {
		return fmt.Errorf("no download information stored")
	}
	if ref.Size > maxMediaBytes {
		return fmt.Errorf("media is larger than %d MiB", maxMediaBytes>>20)
	}
	event := a.downloadMedia(ctx, chat, id, ref)
	if event == nil {
		return fmt.Errorf("download failed; the media may have expired")
	}
	a.hub.broadcast(event)
	return nil
}

// DownloadChatMedia asynchronously downloads missing media (images, and
// videos/documents up to previewDownloadMaxBytes) for one chat using the
// keys in the stored raw protobufs, broadcasting a media event per file.
// The reply returns immediately; failures are logged, not reported.
func (a *App) DownloadChatMedia(ctx context.Context, chat string, limit int) error {
	if chat == "" {
		return fmt.Errorf("no chat")
	}
	if !a.mediaEnabled {
		return fmt.Errorf("media downloads are disabled")
	}
	if a.mock {
		return fmt.Errorf("media downloads are not available in mock mode")
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
	}
	targets, err := a.store.MessagesNeedingDownload(chat, limit, "image", "video", "document")
	if err != nil {
		return fmt.Errorf("list media: %w", err)
	}
	for _, m := range targets {
		if len(m.Raw) == 0 {
			continue
		}
		var raw waE2E.Message
		if err := proto.Unmarshal(m.Raw, &raw); err != nil {
			continue
		}
		ref := mediaRefFromMessage(&raw)
		if ref == nil || ref.Download == nil {
			continue
		}
		if ref.Size > maxMediaBytes ||
			((ref.Kind == "video" || ref.Kind == "document") &&
				ref.Size > previewDownloadMaxBytes) {
			log.Printf("preview media %s/%s skipped: %d bytes over cap", chat, m.ID, ref.Size)
			continue
		}
		select {
		case a.dlSem <- struct{}{}:
		case <-a.closed:
			return nil
		case <-ctx.Done():
			return nil
		}
		go func(chat, id string, ref *mediaRef) {
			defer func() { <-a.dlSem }()
			dctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if ev := a.downloadMedia(dctx, chat, id, ref); ev != nil {
				a.hub.broadcast(ev)
			}
		}(chat, m.ID, ref)
	}
	return nil
}

type uploadProgressFunc func(state string, percent int)

func (a *App) registerUpload(c *wsClient, id int64) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	a.uploadsMu.Lock()
	if a.uploads == nil {
		a.uploads = make(map[uploadKey]context.CancelFunc)
	}
	a.uploads[uploadKey{client: c, id: id}] = cancel
	a.uploadsMu.Unlock()
	return ctx, cancel
}

func (a *App) unregisterUpload(c *wsClient, id int64) {
	a.uploadsMu.Lock()
	delete(a.uploads, uploadKey{client: c, id: id})
	a.uploadsMu.Unlock()
}

func (a *App) cancelUpload(c *wsClient, id int64) {
	a.uploadsMu.Lock()
	cancel := a.uploads[uploadKey{client: c, id: id}]
	a.uploadsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) Upload(ctx context.Context, chat, path, caption string, progress uploadProgressFunc) error {
	report := func(state string, percent int) {
		if progress != nil {
			progress(state, percent)
		}
	}
	report("reading", 5)
	if chat == "" {
		return fmt.Errorf("no chat")
	}
	if path == "" {
		return fmt.Errorf("no file")
	}
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return err
	}
	if jid.Server == types.NewsletterServer {
		return fmt.Errorf("WhatsApp channels are read-only")
	}
	if a.mock {
		report("uploading", 50)
		if err := ctx.Err(); err != nil {
			report("cancelled", 0)
			return err
		}
		if err := a.mockUpload(chat, path, caption, jid); err != nil {
			return err
		}
		report("done", 100)
		return nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return errNotPaired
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
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	kind := guessMediaKind(path, mimeType)
	uploadType := uploadTypeFor(kind)
	report("uploading", 50)
	if err := ctx.Err(); err != nil {
		report("cancelled", 0)
		return err
	}
	upload, err := a.cli.Upload(ctx, data, uploadType)
	if err != nil {
		if ctx.Err() != nil {
			report("cancelled", 0)
			return ctx.Err()
		}
		return fmt.Errorf("upload: %w", err)
	}
	report("sending", 90)
	name := filepath.Base(path)
	msg := buildMediaMessage(kind, mimeType, name, caption, upload, data)
	expiration := a.chatExpiration(chat)
	attachExpiration(msg, expiration)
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
		Text:       mediaLabel(kind, name, caption),
		FromMe:     true,
		IsGroup:    jid.Server == types.GroupServer,
		MediaKind:  kind,
		MediaPath:  path,
		MediaMIME:  mimeType,
		MediaName:  name,
		MediaSize:  int64(len(data)),
		ExpiresAt:  expiresAt(resp.Timestamp.Unix(), expiration),
		Raw:        marshalRaw(msg),
	}
	if m.ChatName == chat {
		m.ChatName = ""
	}
	if _, err := a.store.InsertMessage(m); err != nil {
		return err
	}
	a.hub.broadcast(eventMessage{Event: "message", Message: m})
	report("done", 100)
	return nil
}

func buildMediaMessage(kind, mimeType, name, caption string, up whatsmeow.UploadResponse,
	data []byte) *waE2E.Message {
	ts := time.Now().Unix()
	switch kind {
	case "image":
		im := &waE2E.ImageMessage{
			URL:               proto.String(up.URL),
			DirectPath:        proto.String(up.DirectPath),
			Mimetype:          proto.String(mimeType),
			Caption:           proto.String(caption),
			FileSHA256:        up.FileSHA256,
			FileEncSHA256:     up.FileEncSHA256,
			FileLength:        proto.Uint64(up.FileLength),
			MediaKey:          up.MediaKey,
			MediaKeyTimestamp: proto.Int64(ts),
		}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			im.Width = proto.Uint32(uint32(cfg.Width))
			im.Height = proto.Uint32(uint32(cfg.Height))
		}
		return &waE2E.Message{ImageMessage: im}
	case "video":
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			URL:               proto.String(up.URL),
			DirectPath:        proto.String(up.DirectPath),
			Mimetype:          proto.String(mimeType),
			Caption:           proto.String(caption),
			FileSHA256:        up.FileSHA256,
			FileEncSHA256:     up.FileEncSHA256,
			FileLength:        proto.Uint64(up.FileLength),
			MediaKey:          up.MediaKey,
			MediaKeyTimestamp: proto.Int64(ts),
		}}
	case "audio":
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			URL:               proto.String(up.URL),
			DirectPath:        proto.String(up.DirectPath),
			Mimetype:          proto.String(mimeType),
			FileSHA256:        up.FileSHA256,
			FileEncSHA256:     up.FileEncSHA256,
			FileLength:        proto.Uint64(up.FileLength),
			MediaKey:          up.MediaKey,
			MediaKeyTimestamp: proto.Int64(ts),
		}}
	default:
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			URL:               proto.String(up.URL),
			DirectPath:        proto.String(up.DirectPath),
			Mimetype:          proto.String(mimeType),
			Title:             proto.String(name),
			FileName:          proto.String(name),
			Caption:           proto.String(caption),
			FileSHA256:        up.FileSHA256,
			FileEncSHA256:     up.FileEncSHA256,
			FileLength:        proto.Uint64(up.FileLength),
			MediaKey:          up.MediaKey,
			MediaKeyTimestamp: proto.Int64(ts),
		}}
	}
}
