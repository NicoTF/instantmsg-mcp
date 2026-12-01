package whatsapp

import (
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func testJID(t *testing.T, raw string) types.JID {
	t.Helper()
	jid, err := types.ParseJID(raw)
	if err != nil {
		t.Fatalf("ParseJID(%q): %v", raw, err)
	}
	return jid
}

func TestOpaqueIDs(t *testing.T) {
	accountID := "wa:main"
	user := testJID(t, "393331234567@s.whatsapp.net")
	group := testJID(t, "120363000000000000@g.us")
	channel := testJID(t, "120363000000000001@newsletter")

	if got := ChatID(accountID, user); got != "wa:main:393331234567@s.whatsapp.net" {
		t.Fatalf("ChatID = %q", got)
	}
	if got := ContactID(accountID, group); got != "wa:main:120363000000000000@g.us" {
		t.Fatalf("ContactID = %q", got)
	}
	chat := NewChatRef(accountID, user)
	if got := MessageID(chat, "3EB0ABC"); got != "wa:main:393331234567@s.whatsapp.net#3EB0ABC" {
		t.Fatalf("MessageID = %q", got)
	}

	parsed, err := ParseChatID(accountID, chat.String())
	if err != nil {
		t.Fatalf("ParseChatID: %v", err)
	}
	if parsed.JID != user {
		t.Fatalf("parsed jid = %v", parsed.JID)
	}
	native, err := ParseMessageID(chat, MessageID(chat, "3EB0ABC"))
	if err != nil || native != "3EB0ABC" {
		t.Fatalf("ParseMessageID = %q, %v", native, err)
	}

	for _, raw := range []string{
		"",
		"wa:main",
		"tg:main:123@s.whatsapp.net",
		"wa:main:not-a-jid",
		"wa:main:123@unsupported.example",
	} {
		if _, err := ParseChatID(accountID, raw); err == nil {
			t.Fatalf("ParseChatID(%q) succeeded", raw)
		}
	}
	if _, err := ParseMessageID(chat, "wa:main:other@s.whatsapp.net#1"); err == nil {
		t.Fatal("ParseMessageID accepted a message of another chat")
	}
	if _, err := ParseMessageID(chat, chat.String()+"#"); err == nil {
		t.Fatal("ParseMessageID accepted an empty native id")
	}
	if _, err := ParseContactID(accountID, ContactID(accountID, group)); err == nil {
		t.Fatal("ParseContactID accepted a group")
	}
	if _, err := ParseContactID(accountID, ContactID(accountID, channel)); err == nil {
		t.Fatal("ParseContactID accepted a newsletter")
	}
	if jid, err := ParseContactID(accountID, ContactID(accountID, user)); err != nil || jid != user {
		t.Fatalf("ParseContactID = %v, %v", jid, err)
	}
}

func TestChatKindFor(t *testing.T) {
	tests := map[string]connectorv1.ChatKind{
		"393331234567@s.whatsapp.net":   connectorv1.ChatKind_CHAT_KIND_DIRECT,
		"123456789@lid":                 connectorv1.ChatKind_CHAT_KIND_DIRECT,
		"120363000000000000@g.us":       connectorv1.ChatKind_CHAT_KIND_GROUP,
		"120363000000000001@newsletter": connectorv1.ChatKind_CHAT_KIND_CHANNEL,
	}
	for raw, want := range tests {
		if got := ChatKindFor(testJID(t, raw)); got != want {
			t.Fatalf("ChatKindFor(%q) = %v, want %v", raw, got, want)
		}
	}
	if !IsLID(testJID(t, "123456789@lid")) {
		t.Fatal("IsLID did not detect a LID")
	}
	if IsLID(testJID(t, "393331234567@s.whatsapp.net")) {
		t.Fatal("IsLID detected a phone JID as LID")
	}
	if !IsUserJID(testJID(t, "393331234567@s.whatsapp.net")) || IsUserJID(testJID(t, "1@g.us")) {
		t.Fatal("IsUserJID returned the wrong value")
	}
	if !strings.HasPrefix(MessageID(NewChatRef("wa:main", testJID(t, "1@g.us")), "x"), "wa:main:") {
		t.Fatal("message id does not carry the account prefix")
	}
}
