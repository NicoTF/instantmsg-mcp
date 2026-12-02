package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

const (
	defaultSearchLimit = 50
	maxSearchLimit     = 100
)

// SearchMessages runs a full-text query over the ingested message store.
// It returns at most limit hits and whether more rows follow.
func (s *Store) SearchMessages(ctx context.Context, query MessageQuery) ([]MessageHit, bool, error) {
	if s == nil || s.pool == nil {
		return nil, false, errors.New("store: not configured")
	}
	query.Query = strings.TrimSpace(query.Query)
	if query.Query == "" {
		return nil, false, errors.New("store: search query is required")
	}
	limit := normalizeSearchLimit(query.Limit)
	language := normalizeSearchLanguage(query.Language)

	var cursorScore any
	var cursorTS any
	cursorID := ""
	if query.Cursor != nil {
		cursorScore = query.Cursor.Score
		cursorTS = query.Cursor.TS.UTC()
		cursorID = query.Cursor.ID
	}

	rows, err := s.pool.Query(ctx, `
		WITH tsq AS (
			SELECT websearch_to_tsquery('simple', $1::text) AS simple,
			       websearch_to_tsquery('italian', $1::text) AS italian
		), hits AS (
			SELECT m.id, m.chat_id, m.sender_id, m.ts, m.direction, m.kind, m.text,
			       m.reply_to_id, m.media_ref, m.edited_at, m.deleted,
			       c.title AS chat_title,
			       CASE $2::text
			         WHEN 'simple' THEN ts_rank_cd(m.search_simple, tsq.simple)
			         WHEN 'italian' THEN ts_rank_cd(m.search_italian, tsq.italian)
			         ELSE GREATEST(ts_rank_cd(m.search_simple, tsq.simple),
			                       ts_rank_cd(m.search_italian, tsq.italian))
			       END AS score
			FROM messages m
			JOIN chats c ON c.id = m.chat_id
			CROSS JOIN tsq
			WHERE NOT m.deleted
			  AND m.text IS NOT NULL
			  AND btrim(m.text) <> ''
			  AND (
			    ($2::text = 'simple' AND m.search_simple @@ tsq.simple)
			    OR ($2::text = 'italian' AND m.search_italian @@ tsq.italian)
			    OR ($2::text = 'auto' AND (m.search_simple @@ tsq.simple OR m.search_italian @@ tsq.italian))
			  )
			  AND ($3::text = '' OR m.account_id = $3)
			  AND ($4::text = '' OR m.chat_id = $4)
			  AND ($5::text = '' OR m.sender_id = $5)
			  AND ($6::timestamptz IS NULL OR m.ts < $6)
			  AND ($7::timestamptz IS NULL OR m.ts > $7)
		)
		SELECT id, chat_id, sender_id, ts, direction, kind, text, reply_to_id,
		       media_ref, edited_at, deleted, chat_title, score
		FROM hits
		WHERE ($8::float4 IS NULL OR (score, ts, id) < ($8, $9::timestamptz, $10::text))
		ORDER BY score DESC, ts DESC, id DESC
		LIMIT $11`,
		query.Query, language, query.AccountID, query.ChatID, query.SenderID,
		query.Before, query.After, cursorScore, cursorTS, cursorID, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()

	hits := make([]MessageHit, 0, limit+1)
	for rows.Next() {
		hit, err := scanMessageHit(rows)
		if err != nil {
			return nil, false, err
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate message search: %w", err)
	}
	more := len(hits) > limit
	if more {
		hits = hits[:limit]
	}
	return hits, more, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMessageHit(row rowScanner) (MessageHit, error) {
	var (
		id, chatID, direction, kind string
		senderID, text, replyToID   *string
		ts                          time.Time
		editedAt                    *time.Time
		deleted                     bool
		mediaRaw                    []byte
		chatTitle                   string
		score                       float64
	)
	err := row.Scan(&id, &chatID, &senderID, &ts, &direction, &kind, &text,
		&replyToID, &mediaRaw, &editedAt, &deleted, &chatTitle, &score)
	if err != nil {
		return MessageHit{}, fmt.Errorf("scan message search hit: %w", err)
	}
	message := &connectorv1.Message{
		Id:        id,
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
	if editedAt != nil && !editedAt.IsZero() {
		message.EditedAt = timestamppb.New(editedAt.UTC())
	}
	message.MediaRef = decodeMediaRef(mediaRaw)
	return MessageHit{Message: message, ChatTitle: chatTitle, Score: score}, nil
}

// SearchContacts runs a trigram search over the synced contact list.
func (s *Store) SearchContacts(ctx context.Context, query ContactQuery) ([]ContactHit, bool, error) {
	if s == nil || s.pool == nil {
		return nil, false, errors.New("store: not configured")
	}
	query.Query = strings.TrimSpace(query.Query)
	if query.Query == "" {
		return nil, false, errors.New("store: contact query is required")
	}
	limit := normalizeSearchLimit(query.Limit)

	var cursorScore any
	cursorID := ""
	if query.Cursor != nil {
		cursorScore = query.Cursor.Score
		cursorID = query.Cursor.ID
	}

	rows, err := s.pool.Query(ctx, `
		WITH hits AS (
			SELECT id, account_id, display_name, phone, username, is_saved,
			       GREATEST(similarity(display_name, $1), similarity(phone, $1), similarity(username, $1)) AS score
			FROM contacts
			WHERE ($2::text = '' OR account_id = $2)
			  AND (display_name ILIKE '%' || $1 || '%'
			       OR phone LIKE '%' || $1 || '%'
			       OR username ILIKE '%' || $1 || '%'
			       OR display_name % $1
			       OR username % $1)
		)
		SELECT id, account_id, display_name, phone, username, is_saved, score
		FROM hits
		WHERE ($3::float4 IS NULL OR (score, id) < ($3, $4::text))
		ORDER BY score DESC, id DESC
		LIMIT $5`,
		query.Query, query.AccountID, cursorScore, cursorID, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("search contacts: %w", err)
	}
	defer rows.Close()

	hits := make([]ContactHit, 0, limit+1)
	for rows.Next() {
		var (
			id, accountID, displayName, phone, username string
			isSaved                                     bool
			score                                       float64
		)
		if err := rows.Scan(&id, &accountID, &displayName, &phone, &username, &isSaved, &score); err != nil {
			return nil, false, fmt.Errorf("scan contact search hit: %w", err)
		}
		hits = append(hits, ContactHit{
			Contact: &connectorv1.Contact{
				Id:          id,
				AccountId:   accountID,
				DisplayName: displayName,
				Phone:       phone,
				Username:    username,
				IsSaved:     isSaved,
			},
			Score: score,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate contact search: %w", err)
	}
	more := len(hits) > limit
	if more {
		hits = hits[:limit]
	}
	return hits, more, nil
}

func normalizeSearchLimit(limit int) int {
	if limit <= 0 {
		return defaultSearchLimit
	}
	if limit > maxSearchLimit {
		return maxSearchLimit
	}
	return limit
}

func normalizeSearchLanguage(language string) string {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "simple":
		return "simple"
	case "italian":
		return "italian"
	default:
		return "auto"
	}
}

func directionFromName(value string) connectorv1.Direction {
	if value == "outgoing" {
		return connectorv1.Direction_DIRECTION_OUTGOING
	}
	return connectorv1.Direction_DIRECTION_INCOMING
}

func messageKindFromName(value string) connectorv1.MessageKind {
	switch value {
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
