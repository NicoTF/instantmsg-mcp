package telegram

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
)

// PeerKind is the native Telegram peer kind used in opaque ids.
type PeerKind string

const (
	peerKindUser    PeerKind = "user"
	peerKindChat    PeerKind = "chat"
	peerKindChannel PeerKind = "channel"
)

// ChatRef is a parsed opaque chat id.
type ChatRef struct {
	AccountID string
	Kind      PeerKind
	ID        int64
}

// String returns the opaque chat id.
func (c ChatRef) String() string {
	return fmt.Sprintf("%s:%s:%d", c.AccountID, c.Kind, c.ID)
}

// ContactID returns the opaque contact id for a Telegram peer.
func ContactID(accountID string, kind PeerKind, id int64) string {
	return ChatRef{AccountID: accountID, Kind: kind, ID: id}.String()
}

// MessageID returns an opaque message id for a platform message.
func MessageID(chat ChatRef, platformID int) string {
	return chat.String() + "#" + strconv.Itoa(platformID)
}

// ParseChatID parses an opaque chat id belonging to accountID.
func ParseChatID(accountID, raw string) (ChatRef, error) {
	prefix := accountID + ":"
	native, ok := strings.CutPrefix(raw, prefix)
	if !ok || native == "" {
		return ChatRef{}, fmt.Errorf("chat id %q does not belong to account %q", raw, accountID)
	}
	kindRaw, idRaw, ok := strings.Cut(native, ":")
	if !ok || idRaw == "" || strings.Contains(idRaw, ":") {
		return ChatRef{}, fmt.Errorf("invalid chat id %q: want %s:<user|chat|channel>:<id>", raw, accountID)
	}
	kind := PeerKind(kindRaw)
	switch kind {
	case peerKindUser, peerKindChat, peerKindChannel:
	default:
		return ChatRef{}, fmt.Errorf("invalid chat id %q: unknown peer kind %q", raw, kindRaw)
	}
	id, err := strconv.ParseInt(idRaw, 10, 64)
	if err != nil || id == 0 {
		return ChatRef{}, fmt.Errorf("invalid chat id %q: invalid peer id", raw)
	}
	return ChatRef{AccountID: accountID, Kind: kind, ID: id}, nil
}

// ParseMessageID parses an opaque message id belonging to chat.
func ParseMessageID(chat ChatRef, raw string) (int, error) {
	prefix := chat.String() + "#"
	value, ok := strings.CutPrefix(raw, prefix)
	if !ok || value == "" {
		return 0, fmt.Errorf("message id %q does not belong to chat %q", raw, chat.String())
	}
	id, err := strconv.Atoi(value)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid message id %q", raw)
	}
	return id, nil
}

// chatRefFromPeer converts a raw Telegram peer to an opaque chat reference.
func chatRefFromPeer(accountID string, peer tg.PeerClass) (ChatRef, bool) {
	switch p := peer.(type) {
	case *tg.PeerUser:
		return ChatRef{AccountID: accountID, Kind: peerKindUser, ID: p.UserID}, true
	case *tg.PeerChat:
		return ChatRef{AccountID: accountID, Kind: peerKindChat, ID: p.ChatID}, true
	case *tg.PeerChannel:
		return ChatRef{AccountID: accountID, Kind: peerKindChannel, ID: p.ChannelID}, true
	default:
		return ChatRef{}, false
	}
}
