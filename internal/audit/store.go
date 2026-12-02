package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store persists audit records in Postgres. The audit_log table rejects UPDATE
// and DELETE at the database level.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Postgres audit store.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Append inserts one record.
func (s *Store) Append(ctx context.Context, entry Entry) error {
	if s == nil || s.pool == nil {
		return errors.New("audit: store is not configured")
	}
	if entry.Tool == "" {
		return errors.New("audit: tool is required")
	}
	if entry.Outcome == "" {
		return errors.New("audit: outcome is required")
	}
	preview := entry.ArgsPreview
	if len(preview) == 0 {
		preview = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_log
			(token_id, tool, args_hash, args_preview, account_id, chat_id, outcome, error_code, trace_id)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, $9)`,
		entry.TokenID, entry.Tool, entry.ArgsHash, string(preview),
		entry.AccountID, entry.ChatID, entry.Outcome, entry.ErrorCode, entry.TraceID)
	if err != nil {
		return fmt.Errorf("audit: insert record: %w", err)
	}
	return nil
}
