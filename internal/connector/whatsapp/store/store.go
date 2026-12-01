// Package store persists the WhatsApp connector state in Postgres: the
// connector-local chat/message mirror used by the read tools, plus the shared
// event outbox and send idempotency results. The whatsmeow session itself lives
// in the dedicated wa_store schema managed by the library.
package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
)

const connectorName = "whatsapp"

// Store is the Postgres-backed state of one WhatsApp account.
type Store struct {
	pool      *pgxpool.Pool
	accountID string
	outbox    *persistence.Outbox
	idem      *persistence.Idempotency
}

// New returns a store for accountID.
func New(pool *pgxpool.Pool, accountID string) *Store {
	return &Store{
		pool:      pool,
		accountID: accountID,
		outbox:    persistence.NewOutbox(pool, accountID),
		idem:      persistence.NewIdempotency(pool, accountID),
	}
}

// AccountID returns the account this store belongs to.
func (s *Store) AccountID() string { return s.accountID }

// EnsureAccount inserts the account row when it does not exist yet.
func (s *Store) EnsureAccount(ctx context.Context) error {
	return persistence.EnsureAccount(ctx, s.pool, s.accountID, connectorName)
}

// SetAccountStatus persists the account status, display name and capabilities.
func (s *Store) SetAccountStatus(ctx context.Context, status, displayName string, capabilities any) error {
	return persistence.SetAccountStatus(ctx, s.pool, s.accountID, connectorName, status, displayName, capabilities)
}

// Outbox returns the connector event outbox.
func (s *Store) Outbox() *persistence.Outbox { return s.outbox }

// Idempotency returns the send idempotency store.
func (s *Store) Idempotency() *persistence.Idempotency { return s.idem }

// ChatID returns the opaque chat id of a native WhatsApp JID string.
func ChatID(accountID, nativeJID string) string { return accountID + ":" + nativeJID }

// MessageID returns the opaque id of a native WhatsApp message.
func MessageID(chatID, nativeID string) string { return chatID + "#" + nativeID }

// chatKindName maps the normalized kind to the database value.
func chatKindName(kind connectorv1.ChatKind) string {
	switch kind {
	case connectorv1.ChatKind_CHAT_KIND_GROUP:
		return "group"
	case connectorv1.ChatKind_CHAT_KIND_CHANNEL:
		return "channel"
	case connectorv1.ChatKind_CHAT_KIND_DIRECT:
		return "direct"
	default:
		return ""
	}
}

// chatKindFromName maps a database kind to the normalized enum.
func chatKindFromName(name string) connectorv1.ChatKind {
	switch name {
	case "group":
		return connectorv1.ChatKind_CHAT_KIND_GROUP
	case "channel":
		return connectorv1.ChatKind_CHAT_KIND_CHANNEL
	case "direct":
		return connectorv1.ChatKind_CHAT_KIND_DIRECT
	default:
		return connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED
	}
}

// messageKindName maps the normalized kind to the database value.
func messageKindName(kind connectorv1.MessageKind) string {
	switch kind {
	case connectorv1.MessageKind_MESSAGE_KIND_IMAGE:
		return "image"
	case connectorv1.MessageKind_MESSAGE_KIND_AUDIO:
		return "audio"
	case connectorv1.MessageKind_MESSAGE_KIND_VIDEO:
		return "video"
	case connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT:
		return "document"
	case connectorv1.MessageKind_MESSAGE_KIND_STICKER:
		return "sticker"
	case connectorv1.MessageKind_MESSAGE_KIND_LOCATION:
		return "location"
	case connectorv1.MessageKind_MESSAGE_KIND_CONTACT:
		return "contact"
	case connectorv1.MessageKind_MESSAGE_KIND_REACTION:
		return "reaction"
	case connectorv1.MessageKind_MESSAGE_KIND_POLL:
		return "poll"
	case connectorv1.MessageKind_MESSAGE_KIND_SYSTEM:
		return "system"
	default:
		return "text"
	}
}

// messageKindFromName maps a database kind to the normalized enum.
func messageKindFromName(name string) connectorv1.MessageKind {
	switch name {
	case "image":
		return connectorv1.MessageKind_MESSAGE_KIND_IMAGE
	case "audio":
		return connectorv1.MessageKind_MESSAGE_KIND_AUDIO
	case "video":
		return connectorv1.MessageKind_MESSAGE_KIND_VIDEO
	case "document":
		return connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT
	case "sticker":
		return connectorv1.MessageKind_MESSAGE_KIND_STICKER
	case "location":
		return connectorv1.MessageKind_MESSAGE_KIND_LOCATION
	case "contact":
		return connectorv1.MessageKind_MESSAGE_KIND_CONTACT
	case "reaction":
		return connectorv1.MessageKind_MESSAGE_KIND_REACTION
	case "poll":
		return connectorv1.MessageKind_MESSAGE_KIND_POLL
	case "system":
		return connectorv1.MessageKind_MESSAGE_KIND_SYSTEM
	default:
		return connectorv1.MessageKind_MESSAGE_KIND_TEXT
	}
}

// directionName maps the normalized direction to the database value.
func directionName(direction connectorv1.Direction) string {
	if direction == connectorv1.Direction_DIRECTION_OUTGOING {
		return "outgoing"
	}
	return "incoming"
}

// directionFromName maps a database direction to the normalized enum.
func directionFromName(name string) connectorv1.Direction {
	if name == "outgoing" {
		return connectorv1.Direction_DIRECTION_OUTGOING
	}
	return connectorv1.Direction_DIRECTION_INCOMING
}

// ErrInvalidCursor is returned when a page token cannot be decoded.
var ErrInvalidCursor = errors.New("page token is invalid")

// ErrChatNotFound is returned when a chat id is unknown to the connector.
var ErrChatNotFound = errors.New("chat not found")
