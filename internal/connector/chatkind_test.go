package connector

import "testing"

func TestChatKindFromChatID(t *testing.T) {
	cases := []struct {
		chatID string
		kind   string
		known  bool
	}{
		{"wa:main:393331234567@s.whatsapp.net", "direct", true},
		{"wa:main:120363000000000000@g.us", "group", true},
		{"wa:main:updates@newsletter", "channel", true},
		{"tg:personal:user:123", "direct", true},
		{"tg:personal:chat:123", "group", true},
		{"tg:personal:channel:123", "", false},
		{"invalid", "", false},
		{"", "", false},
		{"wa:main:no-at-sign", "", false},
	}
	for _, tc := range cases {
		kind, known := ChatKindFromChatID(tc.chatID)
		if kind != tc.kind || known != tc.known {
			t.Errorf("ChatKindFromChatID(%q) = %q,%t want %q,%t", tc.chatID, kind, known, tc.kind, tc.known)
		}
	}
}
