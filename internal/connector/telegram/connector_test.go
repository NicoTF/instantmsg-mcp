package telegram

import (
	"testing"
	"time"

	"github.com/gotd/td/tg"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestMatchesChatFilters(t *testing.T) {
	direct := &connectorv1.Chat{
		Id:     "tg:test:user:42",
		Title:  "Alice",
		Kind:   connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Unread: 2,
	}
	mutedChannel := &connectorv1.Chat{
		Id:     "tg:test:channel:7",
		Title:  "News",
		Kind:   connectorv1.ChatKind_CHAT_KIND_CHANNEL,
		Unread: 3,
		Muted:  true,
	}

	tests := []struct {
		name       string
		chat       *connectorv1.Chat
		query      string
		kind       connectorv1.ChatKind
		unreadOnly bool
		want       bool
	}{
		{"no filters", direct, "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, false, true},
		{"query matches case-insensitively", direct, "alice", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, false, true},
		{"query does not match", direct, "bob", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, false, false},
		{"kind matches", direct, "", connectorv1.ChatKind_CHAT_KIND_DIRECT, false, true},
		{"kind does not match", direct, "", connectorv1.ChatKind_CHAT_KIND_CHANNEL, false, false},
		{"unread filter keeps unread unmuted chat", direct, "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, true, true},
		{"unread filter excludes muted chat", mutedChannel, "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, true, false},
		{"muted chat without unread filter", mutedChannel, "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesChatFilters(tc.chat, tc.query, tc.kind, tc.unreadOnly); got != tc.want {
				t.Fatalf("matchesChatFilters = %v, want %v", got, tc.want)
			}
		})
	}

	read := &connectorv1.Chat{Title: "Read", Kind: connectorv1.ChatKind_CHAT_KIND_DIRECT}
	if matchesChatFilters(read, "", connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED, true) {
		t.Fatal("unread filter kept a chat without unread messages")
	}
}

func TestChatFromDialogMuted(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	service := &Service{accountID: "tg:test", now: func() time.Time { return now }}

	future := &tg.PeerNotifySettings{}
	future.SetMuteUntil(int(now.Add(time.Hour).Unix()))
	expired := &tg.PeerNotifySettings{}
	expired.SetMuteUntil(int(now.Add(-time.Hour).Unix()))

	tests := []struct {
		name       string
		notify     tg.PeerNotifySettings
		wantMuted  bool
		wantUnread int32
	}{
		{"muted until future", *future, true, 4},
		{"expired mute", *expired, false, 4},
		{"no notify settings", tg.PeerNotifySettings{}, false, 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dialog := &tg.Dialog{
				Peer:           &tg.PeerUser{UserID: 42},
				UnreadCount:    4,
				NotifySettings: tc.notify,
			}
			chat, ok := service.chatFromDialog(dialog, nil, nil, nil)
			if !ok {
				t.Fatal("chatFromDialog rejected a user dialog")
			}
			if chat.GetMuted() != tc.wantMuted {
				t.Fatalf("Muted = %v, want %v", chat.GetMuted(), tc.wantMuted)
			}
			if chat.GetUnread() != tc.wantUnread {
				t.Fatalf("Unread = %d, want %d", chat.GetUnread(), tc.wantUnread)
			}
		})
	}
}
