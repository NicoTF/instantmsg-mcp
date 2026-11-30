// Package connector holds the gateway-side registry of connector clients.
// Concrete WhatsApp and Telegram connectors live in subpackages.
package connector

import (
	"errors"
	"fmt"
	"strings"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// Entry binds one account id to its gRPC connector client.
type Entry struct {
	AccountID string
	Client    connectorv1.ConnectorServiceClient
}

// Registry maps opaque account ids to connector clients. Entries are kept in
// insertion order so list_accounts is deterministic.
type Registry struct {
	entries []Entry
	byID    map[string]Entry
}

// NewRegistry validates entries and returns a registry. An empty registry is
// valid: it represents a gateway with no connectors configured.
func NewRegistry(entries ...Entry) (*Registry, error) {
	registry := &Registry{byID: make(map[string]Entry, len(entries))}
	for _, entry := range entries {
		if entry.AccountID == "" {
			return nil, errors.New("connector: empty account id")
		}
		if entry.Client == nil {
			return nil, fmt.Errorf("connector: account %q has a nil client", entry.AccountID)
		}
		if _, exists := registry.byID[entry.AccountID]; exists {
			return nil, fmt.Errorf("connector: duplicate account id %q", entry.AccountID)
		}
		registry.entries = append(registry.entries, entry)
		registry.byID[entry.AccountID] = entry
	}
	return registry, nil
}

// Entries returns a copy of the registered entries in insertion order.
func (r *Registry) Entries() []Entry {
	if r == nil {
		return nil
	}
	return append([]Entry(nil), r.entries...)
}

// Lookup returns the entry for accountID.
func (r *Registry) Lookup(accountID string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	entry, ok := r.byID[accountID]
	return entry, ok
}

// AccountIDFromChatID extracts <connector>:<account> from a chat id in the form
// <connector>:<account>:<native id>. Native ids may themselves contain colons.
func AccountIDFromChatID(chatID string) (string, error) {
	parts := strings.SplitN(chatID, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", fmt.Errorf("invalid chat id %q: want <connector>:<account>:<native id>", chatID)
	}
	return parts[0] + ":" + parts[1], nil
}

// NameFromAccountID returns the connector part of <connector>:<account>.
func NameFromAccountID(accountID string) (string, error) {
	parts := strings.SplitN(accountID, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("invalid account id %q: want <connector>:<account>", accountID)
	}
	return parts[0], nil
}
