package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

func contactDisplayName(info types.ContactInfo) string {
	return firstNonEmpty(info.FullName, info.PushName, info.BusinessName,
		info.FirstName)
}

// Contacts returns address-book contacts for starting a new chat.
func (a *App) Contacts(ctx context.Context) ([]Contact, error) {
	if a.mock {
		chats, _ := a.store.ListChats(1000)
		var out []Contact
		for _, c := range chats {
			if c.Kind != "dm" {
				continue
			}
			out = append(out, Contact{JID: c.JID, Name: c.Name})
		}
		sort.SliceStable(out, func(i, j int) bool {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		})
		return out, nil
	}
	if a.cli == nil || !a.cli.IsLoggedIn() {
		return nil, errNotPaired
	}
	all, err := a.cli.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return nil, fmt.Errorf("contacts: %w", err)
	}
	seen := make(map[string]bool)
	out := make([]Contact, 0, len(all))
	for jid, info := range all {
		if jid.Server != types.DefaultUserServer &&
			jid.Server != types.HiddenUserServer {
			continue
		}
		key := jid.ToNonAD().String()
		if seen[key] {
			continue
		}
		seen[key] = true
		name := contactDisplayName(info)
		if name == "" {
			name = jid.User
		}
		out = append(out, Contact{
			JID:      key,
			Name:     name,
			Business: info.BusinessName != "",
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}
