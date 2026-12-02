package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// MessageRecord is a normalized message ready to be mirrored and emitted.
type MessageRecord struct {
	Chat      ChatSeed
	NativeID  string
	SenderID  string
	Timestamp time.Time
	Direction connectorv1.Direction
	Kind      connectorv1.MessageKind
	Text      string
	ReplyToID string
	MediaRef  *connectorv1.MediaRef
	// Payload is the marshaled platform message, kept for media downloads in
	// M4. It is never surfaced to clients.
	Payload []byte
	// Raw is content-free JSON metadata surfaced as connectorv1.Message.raw.
	Raw      []byte
	EditedAt time.Time
}

// MarkReadGroup lists unread messages a read receipt can cover for one sender.
type MarkReadGroup struct {
	SenderID  string
	NativeIDs []string
}

const messageColumns = `chat_id, message_id, native_id, sender_id, ts, direction, kind, text,
	reply_to_id, media_ref, edited_at, deleted, raw`

// IngestMessage mirrors a new message and emits message.new exactly once per
// native id. It reports whether the message was newly inserted.
func (s *Store) IngestMessage(ctx context.Context, rec MessageRecord) (bool, error) {
	if rec.NativeID == "" || rec.Chat.NativeJID == "" {
		return false, errors.New("ingest message: chat jid and native id are required")
	}
	if rec.Chat.LastMessageAt.IsZero() || rec.Timestamp.After(rec.Chat.LastMessageAt) {
		rec.Chat.LastMessageAt = rec.Timestamp
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("ingest message: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Resolve the chat before touching its counters so replayed messages do
	// not inflate the unread count or last_message_at.
	candidates := append([]string{rec.Chat.NativeJID}, rec.Chat.Aliases...)
	nativeJID, _, err := resolveChatJID(ctx, tx, s.accountID, uniqueStrings(candidates), rec.Chat.NativeJID)
	if err != nil {
		return false, err
	}
	if nativeJID == "" {
		nativeJID = rec.Chat.NativeJID
	}
	chatID := ChatID(s.accountID, nativeJID)
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM whatsapp_messages
			WHERE account_id = $1 AND chat_id = $2 AND native_id = $3
		)`, s.accountID, chatID, rec.NativeID).Scan(&exists); err != nil {
		return false, fmt.Errorf("ingest message: check duplicate: %w", err)
	}
	if exists {
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("ingest message: commit: %w", err)
		}
		return false, nil
	}

	chat, changed, err := s.upsertChatTx(ctx, tx, rec.Chat)
	if err != nil {
		return false, err
	}
	if changed {
		if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
			return false, err
		}
	}
	chatID = chat.GetId()
	messageID := MessageID(chatID, rec.NativeID)

	command, err := tx.Exec(ctx, `
		INSERT INTO whatsapp_messages
			(account_id, chat_id, message_id, native_id, sender_id, ts, direction, kind,
			 text, reply_to_id, media_ref, payload, raw, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13::jsonb, $14)
		ON CONFLICT (account_id, chat_id, native_id) DO NOTHING`,
		s.accountID, chatID, messageID, rec.NativeID, rec.SenderID, rec.Timestamp,
		directionName(rec.Direction), messageKindName(rec.Kind), rec.Text,
		rec.ReplyToID, mediaRefJSON(rec.MediaRef), rec.Payload, rawJSON(rec.Raw), editedAt(rec.EditedAt))
	if err != nil {
		return false, fmt.Errorf("ingest message: insert: %w", err)
	}
	if command.RowsAffected() == 0 {
		// A concurrent ingest won the race; roll back the chat counters.
		return false, nil
	}

	event := &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		Payload: &connectorv1.Event_MessageNew{
			MessageNew: s.protoMessage(chatID, rec),
		},
	}
	if err := s.outbox.AppendWith(ctx, tx, event); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("ingest message: commit: %w", err)
	}
	return true, nil
}

// IngestEdit mirrors an edited message and emits message.edited. Edits are
// idempotent: replaying the same edit only rewrites the same values.
func (s *Store) IngestEdit(ctx context.Context, rec MessageRecord) error {
	if rec.NativeID == "" || rec.Chat.NativeJID == "" {
		return errors.New("ingest edit: chat jid and native id are required")
	}
	if rec.EditedAt.IsZero() {
		rec.EditedAt = time.Now().UTC()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ingest edit: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	chat, changed, err := s.upsertChatTx(ctx, tx, rec.Chat)
	if err != nil {
		return err
	}
	if changed {
		if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
			return err
		}
	}
	chatID := chat.GetId()
	messageID := MessageID(chatID, rec.NativeID)
	command, err := tx.Exec(ctx, `
		UPDATE whatsapp_messages
		SET kind = $4, text = $5, reply_to_id = $6, media_ref = $7::jsonb,
		    payload = $8, raw = $9::jsonb, edited_at = $10, sender_id = $11
		WHERE account_id = $1 AND chat_id = $2 AND message_id = $3`,
		s.accountID, chatID, messageID, messageKindName(rec.Kind), rec.Text,
		rec.ReplyToID, mediaRefJSON(rec.MediaRef), rec.Payload, rawJSON(rec.Raw),
		rec.EditedAt, rec.SenderID)
	if err != nil {
		return fmt.Errorf("ingest edit: update: %w", err)
	}
	if command.RowsAffected() == 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO whatsapp_messages
				(account_id, chat_id, message_id, native_id, sender_id, ts, direction, kind,
				 text, reply_to_id, media_ref, payload, raw, edited_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13::jsonb, $14)
			ON CONFLICT (account_id, chat_id, native_id) DO NOTHING`,
			s.accountID, chatID, messageID, rec.NativeID, rec.SenderID, rec.Timestamp,
			directionName(rec.Direction), messageKindName(rec.Kind), rec.Text,
			rec.ReplyToID, mediaRefJSON(rec.MediaRef), rec.Payload, rawJSON(rec.Raw), rec.EditedAt); err != nil {
			return fmt.Errorf("ingest edit: insert: %w", err)
		}
	}
	event := &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_EDITED,
		Payload: &connectorv1.Event_MessageEdited{
			MessageEdited: s.protoMessage(chatID, rec),
		},
	}
	if err := s.outbox.AppendWith(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("ingest edit: commit: %w", err)
	}
	return nil
}

// IngestDeletion mirrors a revoked message and emits message.deleted.
func (s *Store) IngestDeletion(ctx context.Context, chatSeed ChatSeed, nativeID string) error {
	if nativeID == "" || chatSeed.NativeJID == "" {
		return errors.New("ingest deletion: chat jid and native id are required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ingest deletion: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	chat, changed, err := s.upsertChatTx(ctx, tx, chatSeed)
	if err != nil {
		return err
	}
	if changed {
		if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
			return err
		}
	}
	chatID := chat.GetId()
	messageID := MessageID(chatID, nativeID)
	if _, err := tx.Exec(ctx, `
		UPDATE whatsapp_messages SET deleted = true, text = NULL
		WHERE account_id = $1 AND chat_id = $2 AND message_id = $3`,
		s.accountID, chatID, messageID); err != nil {
		return fmt.Errorf("ingest deletion: update: %w", err)
	}
	event := &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_DELETED,
		Payload: &connectorv1.Event_MessageDeleted{
			MessageDeleted: &connectorv1.MessageDeleted{ChatId: chatID, MessageId: messageID},
		},
	}
	if err := s.outbox.AppendWith(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("ingest deletion: commit: %w", err)
	}
	return nil
}

// IngestReceipt appends a delivery/read receipt event.
func (s *Store) IngestReceipt(ctx context.Context, receipt *connectorv1.Receipt) error {
	if receipt == nil {
		return errors.New("ingest receipt: nil receipt")
	}
	return s.outbox.Append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_RECEIPT,
		Payload: &connectorv1.Event_Receipt{
			Receipt: receipt,
		},
	})
}

// ListMessagesOptions filters and paginates one chat history.
type ListMessagesOptions struct {
	ChatID string
	Limit  int
	Cursor string
	Before *time.Time
	After  *time.Time
}

// ListMessages returns one page of messages, newest first.
func (s *Store) ListMessages(ctx context.Context, opts ListMessagesOptions) ([]*connectorv1.Message, string, error) {
	limit := validatePageSize(opts.Limit)
	cursor, err := decodeCursor(opts.Cursor)
	if err != nil {
		return nil, "", err
	}
	var cursorAt *time.Time
	var cursorID string
	if cursor != nil {
		value := cursor.time()
		cursorAt = &value
		cursorID = cursor.I
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+messageColumns+`
		FROM whatsapp_messages
		WHERE account_id = $1 AND chat_id = $2
		  AND ($3::timestamptz IS NULL OR ts < $3)
		  AND ($4::timestamptz IS NULL OR ts > $4)
		  AND ($5::timestamptz IS NULL OR (ts, message_id) < ($5, $6))
		ORDER BY ts DESC, message_id DESC
		LIMIT $7`,
		s.accountID, opts.ChatID, opts.Before, opts.After, cursorAt, cursorID, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()

	messages := make([]*connectorv1.Message, 0, limit+1)
	type scannedMessage struct {
		message *connectorv1.Message
		ts      time.Time
	}
	scanned := make([]scannedMessage, 0, limit+1)
	for rows.Next() {
		message, ts, err := scanMessage(rows)
		if err != nil {
			return nil, "", err
		}
		scanned = append(scanned, scannedMessage{message: message, ts: ts})
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate messages: %w", err)
	}

	next := ""
	if len(scanned) > limit {
		last := scanned[limit-1]
		next = encodeCursor(last.ts, last.message.GetId())
		scanned = scanned[:limit]
	}
	for i := range scanned {
		messages = append(messages, scanned[i].message)
	}
	return messages, next, nil
}

func scanMessage(row pgx.Row) (*connectorv1.Message, time.Time, error) {
	var (
		chatID, messageID, nativeID, direction, kind string
		senderID, text, replyToID                    *string
		ts                                           time.Time
		editedAt                                     *time.Time
		deleted                                      bool
		mediaRaw, raw                                []byte
	)
	err := row.Scan(&chatID, &messageID, &nativeID, &senderID, &ts, &direction, &kind, &text,
		&replyToID, &mediaRaw, &editedAt, &deleted, &raw)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("scan message: %w", err)
	}
	message := &connectorv1.Message{
		Id:        messageID,
		ChatId:    chatID,
		Timestamp: timestamppb.New(ts.UTC()),
		Direction: directionFromName(direction),
		Kind:      messageKindFromName(kind),
		Deleted:   deleted,
	}
	if senderID != nil {
		message.SenderId = *senderID
	}
	if text != nil {
		message.Text = *text
	}
	if replyToID != nil {
		message.ReplyToId = *replyToID
	}
	if raw != nil {
		message.Raw = raw
	}
	if editedAt != nil && !editedAt.IsZero() {
		message.EditedAt = timestamppb.New(editedAt.UTC())
	}
	message.MediaRef = decodeMediaRef(mediaRaw)
	return message, ts.UTC(), nil
}

// LookupMessage returns the sender and timestamp of one native message.
func (s *Store) LookupMessage(ctx context.Context, chatID, nativeID string) (string, time.Time, bool, error) {
	var senderID *string
	var ts time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT sender_id, ts FROM whatsapp_messages
		WHERE account_id = $1 AND chat_id = $2 AND native_id = $3`,
		s.accountID, chatID, nativeID).Scan(&senderID, &ts)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("lookup message: %w", err)
	}
	if senderID == nil {
		return "", ts, true, nil
	}
	return *senderID, ts, true, nil
}

// MessagePayload returns the stored platform payload of one message. It is
// used by the media download path.
func (s *Store) MessagePayload(ctx context.Context, chatID, nativeID string) ([]byte, bool, error) {
	var payload []byte
	err := s.pool.QueryRow(ctx, `
		SELECT payload FROM whatsapp_messages
		WHERE account_id = $1 AND chat_id = $2 AND native_id = $3 AND NOT deleted`,
		s.accountID, chatID, nativeID).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("message payload: %w", err)
	}
	return payload, true, nil
}

// MarkReadCandidates returns the latest unread incoming messages grouped by
// sender, newest first. WhatsApp receipts only cover messages from one sender
// per call.
func (s *Store) MarkReadCandidates(ctx context.Context, chatID string, upTo *time.Time, limit int) ([]MarkReadGroup, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT native_id, COALESCE(sender_id, '')
		FROM whatsapp_messages
		WHERE account_id = $1 AND chat_id = $2
		  AND direction = 'incoming' AND NOT deleted
		  AND ($3::timestamptz IS NULL OR ts <= $3)
		ORDER BY ts DESC, message_id DESC
		LIMIT $4`, s.accountID, chatID, upTo, limit)
	if err != nil {
		return nil, fmt.Errorf("mark read candidates: %w", err)
	}
	defer rows.Close()

	var groups []MarkReadGroup
	index := make(map[string]int)
	for rows.Next() {
		var nativeID, senderID string
		if err := rows.Scan(&nativeID, &senderID); err != nil {
			return nil, fmt.Errorf("scan mark read candidate: %w", err)
		}
		position, ok := index[senderID]
		if !ok {
			position = len(groups)
			index[senderID] = position
			groups = append(groups, MarkReadGroup{SenderID: senderID})
		}
		groups[position].NativeIDs = append(groups[position].NativeIDs, nativeID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mark read candidates: %w", err)
	}
	return groups, nil
}

func (s *Store) protoMessage(chatID string, rec MessageRecord) *connectorv1.Message {
	message := &connectorv1.Message{
		Id:        MessageID(chatID, rec.NativeID),
		ChatId:    chatID,
		SenderId:  rec.SenderID,
		Timestamp: timestamppb.New(rec.Timestamp.UTC()),
		Direction: rec.Direction,
		Kind:      rec.Kind,
		Text:      rec.Text,
		ReplyToId: rec.ReplyToID,
		MediaRef:  rec.MediaRef,
		Raw:       rec.Raw,
	}
	if !rec.EditedAt.IsZero() {
		message.EditedAt = timestamppb.New(rec.EditedAt.UTC())
	}
	return message
}

func editedAt(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC()
}

func rawJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

type mediaRefData struct {
	MediaID   string `json:"media_id"`
	ChatID    string `json:"chat_id"`
	MessageID string `json:"message_id"`
	MimeType  string `json:"mime_type,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	SizeBytes uint64 `json:"size_bytes,omitempty"`
}

func mediaRefJSON(ref *connectorv1.MediaRef) any {
	if ref == nil {
		return nil
	}
	encoded, err := json.Marshal(mediaRefData{
		MediaID:   ref.GetMediaId(),
		ChatID:    ref.GetChatId(),
		MessageID: ref.GetMessageId(),
		MimeType:  ref.GetMimeType(),
		FileName:  ref.GetFileName(),
		SizeBytes: ref.GetSizeBytes(),
	})
	if err != nil {
		return nil
	}
	return string(encoded)
}

func decodeMediaRef(raw []byte) *connectorv1.MediaRef {
	if len(raw) == 0 {
		return nil
	}
	var decoded mediaRefData
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.MediaID == "" {
		return nil
	}
	return &connectorv1.MediaRef{
		MediaId:   decoded.MediaID,
		ChatId:    decoded.ChatID,
		MessageId: decoded.MessageID,
		MimeType:  decoded.MimeType,
		FileName:  decoded.FileName,
		SizeBytes: decoded.SizeBytes,
	}
}
