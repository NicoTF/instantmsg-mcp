package whatsapp

import (
	"testing"

	"go.mau.fi/whatsmeow/types"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestStatusName(t *testing.T) {
	tests := map[connectorv1.AccountStatus]string{
		connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED:   "connected",
		connectorv1.AccountStatus_ACCOUNT_STATUS_PAIRING:     "pairing",
		connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT:  "logged_out",
		connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED:      "banned",
		connectorv1.AccountStatus_ACCOUNT_STATUS_OFFLINE:     "offline",
		connectorv1.AccountStatus_ACCOUNT_STATUS_UNSPECIFIED: "offline",
	}
	for status, want := range tests {
		if got := statusName(status); got != want {
			t.Fatalf("statusName(%v) = %q, want %q", status, got, want)
		}
	}
}

func TestCapabilities(t *testing.T) {
	persisted := AccountCapabilities()
	if persisted["history_fetch"] != true || persisted["read_receipts"] != true {
		t.Fatalf("persisted capabilities = %v", persisted)
	}
	for _, key := range []string{"edit", "delete_for_all", "reactions", "typing"} {
		if persisted[key] != false {
			t.Fatalf("%s capability = %v", key, persisted[key])
		}
	}
	proto := Capabilities()
	if !proto.GetHistoryFetch() || !proto.GetReadReceipts() || proto.GetReactions() {
		t.Fatalf("proto capabilities = %+v", proto)
	}
	if len(proto.GetFormatting()) != 2 {
		t.Fatalf("formatting = %v", proto.GetFormatting())
	}
}

func TestPhoneFor(t *testing.T) {
	phone := testJID(t, "393331234567@s.whatsapp.net")
	if got := phoneFor(phone); got != "+393331234567" {
		t.Fatalf("phoneFor = %q", got)
	}
	if got := phoneFor(testJID(t, "123456789@lid")); got != "" {
		t.Fatalf("phoneFor(lid) = %q", got)
	}
	if got := phoneFor(testJID(t, "120363000000000000@g.us")); got != "" {
		t.Fatalf("phoneFor(group) = %q", got)
	}
	if got := phoneFor(types.EmptyJID); got != "" {
		t.Fatalf("phoneFor(empty) = %q", got)
	}
	if got := phoneFor(types.NewJID("abc", types.DefaultUserServer)); got != "" {
		t.Fatalf("phoneFor(non-numeric) = %q", got)
	}
}
