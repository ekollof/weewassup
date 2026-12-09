package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ExportChat writes all locally stored messages for a chat to a text file and
// returns the path.
func (a *App) ExportChat(chat string) (string, error) {
	if chat == "" {
		return "", fmt.Errorf("no chat given")
	}
	messages, err := a.store.AllMessages(chat)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(a.stateDir, "exports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%s.txt", safeComponent(chat),
		time.Now().Format("20060102-150405"))
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	out := bufio.NewWriter(f)
	stored, _ := a.store.Chat(chat)
	display := stored.Name
	if display == "" {
		display = chat
	}
	fmt.Fprintf(out, "Chat: %s (%s)\n", display, chat)
	fmt.Fprintf(out, "Exported: %s\n\n",
		time.Now().Format("2006-01-02 15:04:05"))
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
	if err := out.Flush(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, nil
}
