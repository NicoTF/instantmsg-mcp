package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SendRecord is the persisted result of an outgoing message.
type SendRecord struct {
	MessageID string
	NativeID  string
	SentAt    time.Time
}

// Idempotency stores the result of a Send keyed by the caller's idempotency
// key, so a retried request returns the original message instead of sending
// twice.
type Idempotency struct {
	pool      *pgxpool.Pool
	accountID string
}

// NewIdempotency returns the send idempotency store of one connector account.
func NewIdempotency(pool *pgxpool.Pool, accountID string) *Idempotency {
	return &Idempotency{pool: pool, accountID: accountID}
}

// Lookup returns a non-expired send result.
func (i *Idempotency) Lookup(ctx context.Context, key string) (SendRecord, bool, error) {
	var record SendRecord
	err := i.pool.QueryRow(ctx, `
		SELECT message_id, native_id, sent_at FROM connector_send_results
		WHERE account_id = $1 AND idempotency_key = $2 AND expires_at > now()`,
		i.accountID, key).Scan(&record.MessageID, &record.NativeID, &record.SentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SendRecord{}, false, nil
	}
	if err != nil {
		return SendRecord{}, false, fmt.Errorf("lookup connector send result: %w", err)
	}
	return record, true, nil
}

// Store records an outgoing message result.
func (i *Idempotency) Store(ctx context.Context, key string, record SendRecord, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("send result ttl must be positive")
	}
	_, err := i.pool.Exec(ctx, `
		INSERT INTO connector_send_results
			(account_id, idempotency_key, message_id, native_id, sent_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (account_id, idempotency_key) DO UPDATE
		SET message_id = EXCLUDED.message_id,
		    native_id = EXCLUDED.native_id,
		    sent_at = EXCLUDED.sent_at,
		    expires_at = EXCLUDED.expires_at`,
		i.accountID, key, record.MessageID, record.NativeID, record.SentAt, time.Now().Add(ttl))
	if err != nil {
		return fmt.Errorf("store connector send result: %w", err)
	}
	return nil
}
