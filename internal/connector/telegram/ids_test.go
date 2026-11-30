package telegram

import "testing"

func TestChatAndMessageIDs(t *testing.T) {
	chat, err := ParseChatID("tg:personal", "tg:personal:channel:123")
	if err != nil {
		t.Fatalf("ParseChatID: %v", err)
	}
	if chat.String() != "tg:personal:channel:123" || chat.Kind != peerKindChannel || chat.ID != 123 {
		t.Fatalf("chat = %+v", chat)
	}
	messageID := MessageID(chat, 456)
	if messageID != "tg:personal:channel:123#456" {
		t.Fatalf("message id = %q", messageID)
	}
	id, err := ParseMessageID(chat, messageID)
	if err != nil || id != 456 {
		t.Fatalf("ParseMessageID = %d, %v", id, err)
	}
	for _, raw := range []string{
		"", "tg:personal", "tg:other:user:1", "tg:personal:user", "tg:personal:user:",
		"tg:personal:bogus:1", "tg:personal:user:0", "tg:personal:user:not-a-number",
	} {
		if _, err := ParseChatID("tg:personal", raw); err == nil {
			t.Errorf("ParseChatID(%q) succeeded", raw)
		}
	}
	for _, raw := range []string{"", "tg:personal:channel:123#", "tg:personal:channel:123#0", "tg:personal:channel:124#456", "bogus"} {
		if _, err := ParseMessageID(chat, raw); err == nil {
			t.Errorf("ParseMessageID(%q) succeeded", raw)
		}
	}
}

func TestPlatformMessageID(t *testing.T) {
	if got := platformMessageID("tg:personal:user:1#42"); got != 42 {
		t.Fatalf("platformMessageID = %d", got)
	}
	if got := platformMessageID("no-hash"); got != 0 {
		t.Fatalf("platformMessageID = %d", got)
	}
}
