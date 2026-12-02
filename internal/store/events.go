package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ListEvents returns events after query.AfterSeq in ascending sequence order.
// The caller compares the result length with the requested limit to detect a
// full page.
func (s *Store) ListEvents(ctx context.Context, query EventQuery) ([]EventRecord, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("store: not configured")
	}
	limit := query.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > 200 {
		limit = 200
	}
	var types any
	if len(query.Types) > 0 {
		types = query.Types
	}
	rows, err := s.pool.Query(ctx, `
		SELECT seq, account_id, type, payload, created_at
		FROM events
		WHERE seq > $1
		  AND ($2::text = '' OR account_id = $2)
		  AND ($3::text[] IS NULL OR type = ANY($3))
		ORDER BY seq
		LIMIT $4`, int64(query.AfterSeq), query.AccountID, types, limit+1) //nolint:gosec // sequence is validated by the tool cursor
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	events := make([]EventRecord, 0, limit+1)
	for rows.Next() {
		var (
			seq       int64
			accountID string
			eventType string
			payload   []byte
			createdAt time.Time
		)
		if err := rows.Scan(&seq, &accountID, &eventType, &payload, &createdAt); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		events = append(events, EventRecord{
			Seq:       uint64(seq), //nolint:gosec // identity sequence is positive
			AccountID: accountID,
			Type:      eventType,
			Payload:   payload,
			CreatedAt: createdAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events: %w", err)
	}
	return events, nil
}

// LatestEventSeq returns the highest event sequence, optionally scoped to one
// account. It returns 0 when no event exists.
func (s *Store) LatestEventSeq(ctx context.Context, accountID string) (uint64, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("store: not configured")
	}
	var seq int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(seq), 0) FROM events
		WHERE ($1::text = '' OR account_id = $1)`, accountID).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("latest event seq: %w", err)
	}
	if seq < 0 {
		return 0, nil
	}
	return uint64(seq), nil
}
