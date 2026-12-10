package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ExportChat writes all locally stored messages for a chat to a file in the
// requested format (txt, json or html) and returns the path.
func (a *App) ExportChat(chat, format string) (string, error) {
	if chat == "" {
		return "", fmt.Errorf("no chat given")
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = "txt"
	}
	if format != "txt" && format != "json" && format != "html" {
		return "", fmt.Errorf("export format must be txt, json or html")
	}
	messages, err := a.store.AllMessages(chat)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(a.stateDir, "exports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	stored, _ := a.store.Chat(chat)
	display := stored.Name
	if display == "" {
		display = chat
	}
	now := time.Now()
	ext := format
	name := fmt.Sprintf("%s-%s.%s", safeComponent(chat),
		now.Format("20060102-150405"), ext)
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	out := bufio.NewWriter(f)
	switch format {
	case "json":
		doc := map[string]any{
			"chat":        chat,
			"title":       display,
			"exported_at": now.Format(time.RFC3339),
			"messages":    messages,
		}
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			return "", err
		}
	case "html":
		fmt.Fprintf(out, "<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\">")
		fmt.Fprintf(out, "<title>%s</title></head><body>\n", html.EscapeString(display))
		fmt.Fprintf(out, "<h1>%s (%s)</h1>\n<p>Exported: %s</p>\n",
			html.EscapeString(display), html.EscapeString(chat),
			html.EscapeString(now.Format("2006-01-02 15:04:05")))
		for _, m := range messages {
			when := time.Unix(m.TS, 0).Local().Format("2006-01-02 15:04:05")
			sender := m.SenderName
			if m.FromMe {
				sender = "me"
			} else if sender == "" {
				sender = m.Sender
			}
			fmt.Fprintf(out, "<div class=\"msg\"><div class=\"head\">[%s] %s</div>",
				html.EscapeString(when), html.EscapeString(sender))
			if m.Text != "" {
				fmt.Fprintf(out, "<pre>%s</pre>", html.EscapeString(m.Text))
			}
			if m.MediaPath != "" {
				fmt.Fprintf(out, "<div>[file: %s]</div>", html.EscapeString(m.MediaPath))
			}
			if m.Reactions != "" {
				fmt.Fprintf(out, "<div>[reactions: %s]</div>", html.EscapeString(m.Reactions))
			}
			fmt.Fprint(out, "</div>\n")
		}
		fmt.Fprint(out, "</body></html>\n")
	default:
		fmt.Fprintf(out, "Chat: %s (%s)\n", display, chat)
		fmt.Fprintf(out, "Exported: %s\n\n",
			now.Format("2006-01-02 15:04:05"))
		for _, m := range messages {
			when := time.Unix(m.TS, 0).Local().Format("2006-01-02 15:04:05")
			sender := m.SenderName
			if m.FromMe {
				sender = "me"
			} else if sender == "" {
				sender = m.Sender
			}
			fmt.Fprintf(out, "[%s] %s\n", when, sender)
			if m.Text != "" {
				fmt.Fprintf(out, "%s\n", m.Text)
			}
			if m.MediaPath != "" {
				fmt.Fprintf(out, "[file: %s]\n", m.MediaPath)
			}
			if m.Reactions != "" {
				fmt.Fprintf(out, "[reactions: %s]\n", m.Reactions)
			}
			fmt.Fprint(out, "\n")
		}
	}
	if err := out.Flush(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, nil
}
