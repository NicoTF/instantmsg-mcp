// Package store is the gateway read model: it ingests normalized connector
// events into Postgres and serves message search, contact search and the event
// feed used by wait_for_events.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// Store is the Postgres-backed gateway read model.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a store backed by pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Pool returns the underlying pool.
func (s *Store) Pool() *pgxpool.Pool {
	return s.pool
}

// ChatSeed carries the minimum chat metadata an ingester needs before it can
// write a message.
type ChatSeed struct {
	ID            string
	AccountID     string
	Kind          string
	Title         string
	Unread        int32
	LastMessageAt *time.Time
	Muted         bool
	Archived      bool
}

// MessageHit is one full-text search result.
type MessageHit struct {
	Message   *connectorv1.Message
	ChatTitle string
	Score     float64
}

// MessageQuery filters message search. Cursor is the keyset position after the
// last returned hit.
type MessageQuery struct {
	Query     string
	Language  string // auto, simple or italian
	AccountID string
	ChatID    string
	SenderID  string
	Before    *time.Time
	After     *time.Time
	Limit     int
	Cursor    *MessageCursor
}

// MessageCursor is the keyset position of a message search result.
type MessageCursor struct {
	Score float64
	TS    time.Time
	ID    string
}

// ContactHit is one contact search result.
type ContactHit struct {
	Contact *connectorv1.Contact
	Score   float64
}

// ContactQuery filters contact search.
type ContactQuery struct {
	Query     string
	AccountID string
	Limit     int
	Cursor    *ContactCursor
}

// ContactCursor is the keyset position of a contact search result.
type ContactCursor struct {
	Score float64
	ID    string
}

// EventRecord is one gateway event row.
type EventRecord struct {
	Seq       uint64
	AccountID string
	Type      string
	Payload   []byte
	CreatedAt time.Time
}

// EventQuery filters the event feed.
type EventQuery struct {
	AfterSeq  uint64
	AccountID string
	Types     []string
	Limit     int
}

// ApplyResult describes the effect of one ingested connector event.
type ApplyResult struct {
	Appended  bool
	Seq       int64
	EventType string
	ChatID    string
}

// ErrAccountNotFound is returned when an event references an unknown account.
var ErrAccountNotFound = errors.New("store: account not found")

// ensureAccount inserts the account row when it does not exist.
func (s *Store) ensureAccount(ctx context.Context, tx pgx.Tx, accountID, connectorName string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO accounts (id, connector, display_name, status)
		VALUES ($1, $2, '', 'offline')
		ON CONFLICT (id) DO NOTHING`, accountID, connectorName)
	if err != nil {
		return fmt.Errorf("ensure account: %w", err)
	}
	return nil
}

// EnsureAccount inserts the account row when it does not exist.
func (s *Store) EnsureAccount(ctx context.Context, accountID, connectorName string) error {
	if s == nil || s.pool == nil {
		return errors.New("store: not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := s.ensureAccount(ctx, tx, accountID, connectorName); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetAccount updates display name, status and capabilities and reports whether
// anything changed.
func (s *Store) SetAccount(ctx context.Context, accountID, connectorName, displayName, status string, capabilities any) (bool, error) {
	if s == nil || s.pool == nil {
		return false, errors.New("store: not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := s.ensureAccount(ctx, tx, accountID, connectorName); err != nil {
		return false, err
	}
	command, err := tx.Exec(ctx, `
		UPDATE accounts
		SET connector = $2, display_name = $3, status = $4,
		    capabilities = COALESCE($5::jsonb, capabilities), updated_at = now()
		WHERE id = $1
		  AND (connector, display_name, status, capabilities) IS DISTINCT FROM
		      ($2, $3, $4, COALESCE($5::jsonb, capabilities))`,
		accountID, connectorName, displayName, status, capabilitiesJSON(capabilities))
	if err != nil {
		return false, fmt.Errorf("update account: %w", err)
	}
	changed := command.RowsAffected() > 0
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return changed, nil
}

// SetAccountStatus updates only the account status. It is used for
// account.status events emitted while a connector session is already open.
func (s *Store) SetAccountStatus(ctx context.Context, accountID, status string) error {
	if s == nil || s.pool == nil {
		return errors.New("store: not configured")
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE accounts SET status = $2, updated_at = now() WHERE id = $1`,
		accountID, status)
	if err != nil {
		return fmt.Errorf("set account status: %w", err)
	}
	return nil
}

// EnsureChat inserts a chat or fills in missing metadata without changing the
// unread/archive state. It is used before writing a message.
func (s *Store) EnsureChat(ctx context.Context, seed ChatSeed) error {
	if s == nil || s.pool == nil {
		return errors.New("store: not configured")
	}
	if seed.ID == "" || seed.AccountID == "" {
		return errors.New("store: chat id and account id are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := s.ensureChat(ctx, tx, seed); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ensureChat(ctx context.Context, tx pgx.Tx, seed ChatSeed) error {
	kind := normalizeKind(seed.Kind)
	_, err := tx.Exec(ctx, `
		INSERT INTO chats (id, account_id, kind, title, unread, last_message_at, muted, archived)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (id) DO UPDATE SET
			kind = CASE WHEN chats.kind = '' THEN EXCLUDED.kind ELSE chats.kind END,
			title = CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE chats.title END,
			last_message_at = GREATEST(chats.last_message_at, EXCLUDED.last_message_at)`,
		seed.ID, seed.AccountID, kind, seed.Title, maxInt32(seed.Unread, 0),
		seed.LastMessageAt, seed.Muted, seed.Archived)
	if err != nil {
		return fmt.Errorf("ensure chat: %w", err)
	}
	return nil
}

// applyChatUpdate writes authoritative chat metadata and reports whether it
// changed.
func (s *Store) applyChatUpdate(ctx context.Context, tx pgx.Tx, accountID string, chat *connectorv1.Chat) (bool, error) {
	if chat == nil || chat.GetId() == "" {
		return false, errors.New("store: chat update without chat id")
	}
	command, err := tx.Exec(ctx, `
		INSERT INTO chats (id, account_id, kind, title, unread, last_message_at, muted, archived)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (id) DO UPDATE SET
			kind = EXCLUDED.kind,
			title = EXCLUDED.title,
			unread = EXCLUDED.unread,
			last_message_at = EXCLUDED.last_message_at,
			muted = EXCLUDED.muted,
			archived = EXCLUDED.archived
		WHERE (chats.kind, chats.title, chats.unread, chats.last_message_at, chats.muted, chats.archived)
			IS DISTINCT FROM
			(EXCLUDED.kind, EXCLUDED.title, EXCLUDED.unread, EXCLUDED.last_message_at, EXCLUDED.muted, EXCLUDED.archived)`,
		chat.GetId(), accountID, normalizeKind(chatKindName(chat.GetKind())), chat.GetTitle(),
		maxInt32(chat.GetUnread(), 0), timestampValue(chat.GetLastMessageAt()), chat.GetMuted(), chat.GetArchived())
	if err != nil {
		return false, fmt.Errorf("apply chat update: %w", err)
	}
	return command.RowsAffected() > 0, nil
}

// ApplyEvent applies one connector event inside tx and reports whether an event
// row was appended. Replaying the same connector sequence is a no-op.
func (s *Store) ApplyEvent(ctx context.Context, tx pgx.Tx, accountID string, event *connectorv1.Event) (ApplyResult, error) {
	if event == nil {
		return ApplyResult{}, errors.New("store: nil event")
	}
	eventType := eventTypeName(event.GetType())
	if eventType == "" {
		return ApplyResult{}, fmt.Errorf("store: unsupported event type %s", event.GetType())
	}
	result := ApplyResult{EventType: eventType}
	appendEvent := true

	switch payload := event.GetPayload().(type) {
	case *connectorv1.Event_MessageNew:
		message := payload.MessageNew
		if message == nil {
			return ApplyResult{}, errors.New("store: message.new without message")
		}
		if err := s.ensureChat(ctx, tx, ChatSeed{
			ID:            message.GetChatId(),
			AccountID:     accountID,
			Kind:          "",
			LastMessageAt: timestampPtr(message.GetTimestamp()),
		}); err != nil {
			return ApplyResult{}, err
		}
		inserted, err := s.applyMessageNew(ctx, tx, accountID, message)
		if err != nil {
			return ApplyResult{}, err
		}
		appendEvent = inserted
		result.ChatID = message.GetChatId()
	case *connectorv1.Event_MessageEdited:
		message := payload.MessageEdited
		if message == nil {
			return ApplyResult{}, errors.New("store: message.edited without message")
		}
		if err := s.ensureChat(ctx, tx, ChatSeed{
			ID:            message.GetChatId(),
			AccountID:     accountID,
			LastMessageAt: timestampPtr(message.GetTimestamp()),
		}); err != nil {
			return ApplyResult{}, err
		}
		changed, err := s.applyMessageEdit(ctx, tx, accountID, message)
		if err != nil {
			return ApplyResult{}, err
		}
		appendEvent = changed
		result.ChatID = message.GetChatId()
	case *connectorv1.Event_MessageDeleted:
		deleted := payload.MessageDeleted
		if deleted == nil {
			return ApplyResult{}, errors.New("store: message.deleted without payload")
		}
		changed, err := s.applyMessageDelete(ctx, tx, accountID, deleted.GetChatId(), deleted.GetMessageId())
		if err != nil {
			return ApplyResult{}, err
		}
		appendEvent = changed
		result.ChatID = deleted.GetChatId()
	case *connectorv1.Event_ChatUpdated:
		update := payload.ChatUpdated
		if update == nil || update.GetChat() == nil {
			return ApplyResult{}, errors.New("store: chat.updated without chat")
		}
		changed, err := s.applyChatUpdate(ctx, tx, accountID, update.GetChat())
		if err != nil {
			return ApplyResult{}, err
		}
		appendEvent = changed
		result.ChatID = update.GetChat().GetId()
	case *connectorv1.Event_Receipt:
		receipt := payload.Receipt
		if receipt == nil {
			return ApplyResult{}, errors.New("store: receipt without payload")
		}
		result.ChatID = receipt.GetChatId()
	case *connectorv1.Event_AccountStatus:
		// The ingester updates accounts separately; the event itself is still
		// appended for wait_for_events consumers.
	case nil:
		return ApplyResult{}, errors.New("store: event without payload")
	}

	if !appendEvent {
		return result, nil
	}
	payloadJSON, err := eventPayloadJSON(event)
	if err != nil {
		return ApplyResult{}, err
	}
	createdAt := time.Now().UTC()
	if ts := event.GetCreatedAt(); ts != nil && ts.IsValid() {
		createdAt = ts.AsTime().UTC()
	}
	seq, appended, err := s.appendEvent(ctx, tx, accountID, event.GetSeq(), eventType, payloadJSON, createdAt)
	if err != nil {
		return ApplyResult{}, err
	}
	result.Seq = seq
	result.Appended = appended
	return result, nil
}

func (s *Store) applyMessageNew(ctx context.Context, tx pgx.Tx, accountID string, message *connectorv1.Message) (bool, error) {
	command, err := tx.Exec(ctx, `
		INSERT INTO messages
			(id, chat_id, account_id, native_id, sender_id, ts, direction, kind, text,
			 reply_to_id, media_ref, edited_at, deleted, raw)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14::jsonb)
		ON CONFLICT (account_id, native_id) DO NOTHING`,
		message.GetId(), message.GetChatId(), accountID, nativeID(message),
		nullableString(message.GetSenderId()), timestampValue(message.GetTimestamp()),
		directionName(message.GetDirection()), messageKindName(message.GetKind()),
		nullableString(message.GetText()), nullableString(message.GetReplyToId()),
		mediaRefValue(message.GetMediaRef()), nullableTimestamp(message.GetEditedAt()),
		message.GetDeleted(), rawValue(message.GetRaw()))
	if err != nil {
		return false, fmt.Errorf("insert message: %w", err)
	}
	return command.RowsAffected() > 0, nil
}

func (s *Store) applyMessageEdit(ctx context.Context, tx pgx.Tx, accountID string, message *connectorv1.Message) (bool, error) {
	command, err := tx.Exec(ctx, `
		INSERT INTO messages
			(id, chat_id, account_id, native_id, sender_id, ts, direction, kind, text,
			 reply_to_id, media_ref, edited_at, deleted, raw)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, false, $13::jsonb)
		ON CONFLICT (account_id, native_id) DO UPDATE SET
			kind = EXCLUDED.kind,
			text = EXCLUDED.text,
			reply_to_id = EXCLUDED.reply_to_id,
			media_ref = EXCLUDED.media_ref,
			edited_at = EXCLUDED.edited_at,
			deleted = false,
			raw = EXCLUDED.raw,
			sender_id = COALESCE(EXCLUDED.sender_id, messages.sender_id)
		WHERE (messages.kind, messages.text, messages.reply_to_id, messages.media_ref,
		       messages.edited_at, messages.deleted)
		      IS DISTINCT FROM
		      (EXCLUDED.kind, EXCLUDED.text, EXCLUDED.reply_to_id, EXCLUDED.media_ref,
		       EXCLUDED.edited_at, false)`,
		message.GetId(), message.GetChatId(), accountID, nativeID(message),
		nullableString(message.GetSenderId()), timestampValue(message.GetTimestamp()),
		directionName(message.GetDirection()), messageKindName(message.GetKind()),
		nullableString(message.GetText()), nullableString(message.GetReplyToId()),
		mediaRefValue(message.GetMediaRef()), nullableTimestamp(message.GetEditedAt()),
		rawValue(message.GetRaw()))
	if err != nil {
		return false, fmt.Errorf("apply message edit: %w", err)
	}
	return command.RowsAffected() > 0, nil
}

func (s *Store) applyMessageDelete(ctx context.Context, tx pgx.Tx, accountID, chatID, messageID string) (bool, error) {
	command, err := tx.Exec(ctx, `
		UPDATE messages
		SET deleted = true, text = NULL
		WHERE account_id = $1 AND chat_id = $2 AND id = $3 AND NOT deleted`,
		accountID, chatID, messageID)
	if err != nil {
		return false, fmt.Errorf("apply message delete: %w", err)
	}
	return command.RowsAffected() > 0, nil
}

// appendEvent inserts an event row keyed by the connector-local sequence.
func (s *Store) appendEvent(ctx context.Context, tx pgx.Tx, accountID string, sourceSeq uint64, eventType string, payload []byte, createdAt time.Time) (int64, bool, error) {
	var source any
	if sourceSeq > 0 {
		source = int64(sourceSeq) //nolint:gosec // connector sequences fit in bigint
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	var seq int64
	err := tx.QueryRow(ctx, `
		INSERT INTO events (account_id, type, payload, source_seq, created_at)
		VALUES ($1, $2, $3::jsonb, $4, $5)
		ON CONFLICT (account_id, source_seq) WHERE source_seq IS NOT NULL DO NOTHING
		RETURNING seq`, accountID, eventType, string(payload), source, createdAt).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("append event: %w", err)
	}
	return seq, true, nil
}
