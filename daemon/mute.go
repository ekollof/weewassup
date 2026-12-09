package main

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types/events"
)

func parseMuteDuration(value string) (time.Duration, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "", "8h":
		return 8 * time.Hour, true
	case "forever", "inf", "-1":
		return 0, true
	}
	unit := value[len(value)-1]
	if unit == 'd' || unit == 'w' {
		n, err := strconv.Atoi(value[:len(value)-1])
		if err != nil || n <= 0 {
			return 0, false
		}
		hours := 24
		if unit == 'w' {
			hours = 24 * 7
		}
		return time.Duration(n*hours) * time.Hour, true
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}

func muteLabel(d time.Duration) string {
	if d <= 0 {
		return "forever"
	}
	return formatTimer(uint32(d.Seconds()))
}

// applyMute mirrors a mute/unmute from another device.
func (a *App) applyMute(evt *events.Mute) {
	chat := evt.JID.String()
	until := int64(0)
	if evt.Action != nil && evt.Action.GetMuted() {
		end := evt.Action.GetMuteEndTimestamp()
		if end <= 0 {
			until = -1
		} else {
			until = end / 1000
		}
	}
	if err := a.store.SetChatMuted(chat, until); err != nil {
		log.Printf("mute %s: %v", chat, err)
		return
	}
	a.broadcastChat(chat)
}

// SetMuted changes the mute state and reports the human-readable duration.
func (a *App) SetMuted(ctx context.Context, chat string, muted bool, value string) (string, error) {
	jid, err := parseRecipientJID(chat)
	if err != nil {
		return "", err
	}
	duration := time.Duration(0)
	label := "off"
	until := int64(0)
	if muted {
		var ok bool
		duration, ok = parseMuteDuration(value)
		if !ok {
			return "", fmt.Errorf("use 8h, 1d, 1w or forever")
		}
		label = muteLabel(duration)
		if duration > 0 {
			until = time.Now().Add(duration).Unix()
		} else {
			until = -1
		}
	}
	if a.mock {
		if err := a.store.SetChatMuted(chat, until); err != nil {
			return "", err
		}
		a.broadcastChat(chat)
		return label, nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return "", errNotPaired
	}
	if err := a.cli.SendAppState(ctx, appstate.BuildMute(jid, muted, duration)); err != nil {
		return "", err
	}
	if err := a.store.SetChatMuted(chat, until); err != nil {
		return "", err
	}
	a.broadcastChat(chat)
	return label, nil
}

func (a *App) broadcastChat(chat string) {
	if c, err := a.store.Chat(chat); err == nil {
		a.hub.broadcast(eventChat{Event: "chat", Chat: c})
	}
}
