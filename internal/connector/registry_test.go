package connector

import (
	"strings"
	"testing"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestRegistryLifecycle(t *testing.T) {
	client := connectorv1.NewConnectorServiceClient(nil)
	registry, err := NewRegistry(
		Entry{AccountID: "wa:main", Client: client},
		Entry{AccountID: "tg:personal", Client: client},
	)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	entries := registry.Entries()
	if len(entries) != 2 || entries[0].AccountID != "wa:main" || entries[1].AccountID != "tg:personal" {
		t.Fatalf("entries = %+v", entries)
	}
	if _, ok := registry.Lookup("wa:main"); !ok {
		t.Fatal("Lookup(wa:main) failed")
	}
	if _, ok := registry.Lookup("missing"); ok {
		t.Fatal("Lookup(missing) unexpectedly succeeded")
	}
	entries[0].AccountID = "mutated"
	if got := registry.Entries()[0].AccountID; got != "wa:main" {
		t.Fatalf("Entries did not return a copy: %q", got)
	}
}

func TestRegistryValidation(t *testing.T) {
	client := connectorv1.NewConnectorServiceClient(nil)
	tests := []struct {
		name    string
		entries []Entry
		want    string
	}{
		{name: "empty account", entries: []Entry{{Client: client}}, want: "empty account"},
		{name: "nil client", entries: []Entry{{AccountID: "wa:main"}}, want: "nil client"},
		{name: "duplicate", entries: []Entry{{AccountID: "wa:main", Client: client}, {AccountID: "wa:main", Client: client}}, want: "duplicate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewRegistry(tc.entries...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewRegistry error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestAccountIDFromChatID(t *testing.T) {
	tests := []struct {
		chatID string
		want   string
		ok     bool
	}{
		{chatID: "wa:main:393331234567@s.whatsapp.net", want: "wa:main", ok: true},
		{chatID: "tg:personal:-1001234567890", want: "tg:personal", ok: true},
		{chatID: "wa:main:chat:with:colons", want: "wa:main", ok: true},
		{chatID: "wa:main", ok: false},
		{chatID: ":main:id", ok: false},
		{chatID: "wa::id", ok: false},
		{chatID: "wa:main:", ok: false},
	}
	for _, tc := range tests {
		got, err := AccountIDFromChatID(tc.chatID)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("AccountIDFromChatID(%q) = %q, %v; want %q", tc.chatID, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("AccountIDFromChatID(%q) succeeded, want error", tc.chatID)
		}
	}
}

func TestNameFromAccountID(t *testing.T) {
	if got, err := NameFromAccountID("wa:main"); err != nil || got != "wa" {
		t.Fatalf("NameFromAccountID(wa:main) = %q, %v", got, err)
	}
	if _, err := NameFromAccountID("wa"); err == nil {
		t.Fatal("NameFromAccountID(wa) succeeded, want error")
	}
}
