package whatsapp

import (
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow/types"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// ChatRef is a parsed opaque chat id: <connector>:<account>:<jid>.
type ChatRef struct {
	AccountID string
	JID       types.JID
}

// NewChatRef builds the chat reference of a WhatsApp JID.
func NewChatRef(accountID string, jid types.JID) ChatRef {
	return ChatRef{AccountID: accountID, JID: jid}
}

// String returns the opaque chat id.
func (c ChatRef) String() string { return ChatID(c.AccountID, c.JID) }

// ChatID returns the opaque chat id of a WhatsApp JID.
func ChatID(accountID string, jid types.JID) string {
	return accountID + ":" + jid.String()
}

// ContactID returns the opaque contact id of a WhatsApp JID.
func ContactID(accountID string, jid types.JID) string { return ChatID(accountID, jid) }

// MessageID returns the opaque id of a WhatsApp message.
func MessageID(chat ChatRef, nativeID string) string {
	return chat.String() + "#" + nativeID
}

// ParseChatID parses an opaque chat id belonging to accountID.
func ParseChatID(accountID, raw string) (ChatRef, error) {
	native, ok := strings.CutPrefix(raw, accountID+":")
	if !ok || native == "" {
		return ChatRef{}, fmt.Errorf("chat id %q does not belong to account %q", raw, accountID)
	}
	jid, err := types.ParseJID(native)
	if err != nil || jid.IsEmpty() {
		return ChatRef{}, fmt.Errorf("invalid chat id %q: invalid WhatsApp jid", raw)
	}
	if !knownServer(jid.Server) {
		return ChatRef{}, fmt.Errorf("invalid chat id %q: unsupported WhatsApp jid server", raw)
	}
	return ChatRef{AccountID: accountID, JID: jid}, nil
}

// ParseContactID parses an opaque contact id and requires a user JID.
func ParseContactID(accountID, raw string) (types.JID, error) {
	ref, err := ParseChatID(accountID, raw)
	if err != nil {
		return types.JID{}, err
	}
	if !IsUserJID(ref.JID) {
		return types.JID{}, fmt.Errorf("contact id %q is not a WhatsApp user", raw)
	}
	return ref.JID, nil
}

// ParseMessageID parses an opaque message id belonging to chat.
func ParseMessageID(chat ChatRef, raw string) (string, error) {
	index := strings.LastIndex(raw, "#")
	if index < 0 {
		return "", fmt.Errorf("message id %q does not belong to chat %q", raw, chat.String())
	}
	if raw[:index] != chat.String() {
		return "", fmt.Errorf("message id %q does not belong to chat %q", raw, chat.String())
	}
	native := raw[index+1:]
	if native == "" {
		return "", fmt.Errorf("invalid message id %q", raw)
	}
	return native, nil
}

// ChatKindFor maps a WhatsApp JID server to the normalized chat kind.
func ChatKindFor(jid types.JID) connectorv1.ChatKind {
	switch jid.Server {
	case types.GroupServer:
		return connectorv1.ChatKind_CHAT_KIND_GROUP
	case types.NewsletterServer:
		return connectorv1.ChatKind_CHAT_KIND_CHANNEL
	default:
		return connectorv1.ChatKind_CHAT_KIND_DIRECT
	}
}

// IsUserJID reports whether the JID identifies a person or bot account.
func IsUserJID(jid types.JID) bool {
	switch jid.Server {
	case types.DefaultUserServer, types.LegacyUserServer, types.HiddenUserServer,
		types.HostedServer, types.HostedLIDServer, types.MessengerServer,
		types.InteropServer, types.BotServer:
		return true
	default:
		return false
	}
}

// IsLID reports whether the JID is a Linked ID (LID) JID.
func IsLID(jid types.JID) bool {
	return jid.Server == types.HiddenUserServer || jid.Server == types.HostedLIDServer
}

func knownServer(server string) bool {
	switch server {
	case types.DefaultUserServer, types.LegacyUserServer, types.HiddenUserServer,
		types.HostedServer, types.HostedLIDServer, types.MessengerServer,
		types.InteropServer, types.BotServer, types.GroupServer,
		types.NewsletterServer, types.BroadcastServer:
		return true
	default:
		return false
	}
}
