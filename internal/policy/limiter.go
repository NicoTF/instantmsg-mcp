package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limit reasons are stable, machine-readable strings.
const (
	ReasonChatLimit    = "chat_limit"
	ReasonGlobalLimit  = "global_limit"
	ReasonNewRecipient = "new_recipient"
)

// sendAttemptLock serializes quota reservation across all gateway replicas.
const sendAttemptLock int64 = 0x6d73676d637032 // "msgmcp2"

// Limiter reserves send quota before an outgoing message reaches a connector.
type Limiter interface {
	Reserve(ctx context.Context, limits Limits, accountID, chatID, idempotencyKey string) error
}

// LimitError is returned when a send exceeds the configured limits.
type LimitError struct {
	Reason     string
	RetryAfter time.Duration
}

// Error implements error.
func (e *LimitError) Error() string {
	return fmt.Sprintf("policy: %s limit exceeded", e.Reason)
}

// PostgresLimiter stores send attempts in Postgres so limits hold across
// replicas. The check and the insert run in one transaction under an advisory
// lock, so concurrent requests cannot both pass the last slot.
type PostgresLimiter struct {
	pool *pgxpool.Pool
}

// NewLimiter returns a Postgres-backed limiter.
func NewLimiter(pool *pgxpool.Pool) *PostgresLimiter {
	return &PostgresLimiter{pool: pool}
}

// Reserve enforces the limits and records the attempt. A repeated idempotency
// key bypasses the limits because the connector will deduplicate the send.
func (l *PostgresLimiter) Reserve(ctx context.Context, limits Limits, accountID, chatID, idempotencyKey string) error {
	if l == nil || l.pool == nil {
		return errors.New("policy: limiter is not configured")
	}
	if !limits.Enabled() {
		return nil
	}

	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("policy: begin limiter transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, sendAttemptLock); err != nil {
		return fmt.Errorf("policy: lock limiter: %w", err)
	}

	var duplicate bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM send_attempts
			WHERE account_id = $1 AND idempotency_key = $2
		)`, accountID, idempotencyKey).Scan(&duplicate); err != nil {
		return fmt.Errorf("policy: check idempotency key: %w", err)
	}
	if duplicate {
		return tx.Commit(ctx)
	}

	if limits.PerChat.Enabled() {
		count, oldest, dbNow, err := countChatWindow(ctx, tx, chatID, limits.PerChat.Every)
		if err != nil {
			return err
		}
		if count >= limits.PerChat.Count {
			return &LimitError{Reason: ReasonChatLimit, RetryAfter: retryAfter(oldest, dbNow, limits.PerChat.Every)}
		}
	}

	if limits.Global.Enabled() {
		count, oldest, dbNow, err := countGlobalWindow(ctx, tx, limits.Global.Every)
		if err != nil {
			return err
		}
		if count >= limits.Global.Count {
			return &LimitError{Reason: ReasonGlobalLimit, RetryAfter: retryAfter(oldest, dbNow, limits.Global.Every)}
		}
	}

	if limits.NewRecipientsPerDay != nil {
		var seen bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM send_attempts WHERE chat_id = $1)`, chatID).Scan(&seen); err != nil {
			return fmt.Errorf("policy: check recipient: %w", err)
		}
		if !seen {
			var recent int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM (
					SELECT chat_id FROM send_attempts
					GROUP BY chat_id
					HAVING min(created_at) > now() - interval '24 hours'
				) recent`).Scan(&recent); err != nil {
				return fmt.Errorf("policy: count new recipients: %w", err)
			}
			if recent >= *limits.NewRecipientsPerDay {
				return &LimitError{Reason: ReasonNewRecipient}
			}
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO send_attempts (account_id, chat_id, idempotency_key)
		VALUES ($1, $2, $3)`, accountID, chatID, idempotencyKey); err != nil {
		return fmt.Errorf("policy: record send attempt: %w", err)
	}
	return tx.Commit(ctx)
}

// countChatWindow returns the number of attempts to chatID inside window, plus
// the oldest attempt and the database clock.
func countChatWindow(ctx context.Context, tx pgx.Tx, chatID string, window time.Duration) (int, time.Time, time.Time, error) {
	var (
		count  int
		oldest *time.Time
		dbNow  time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT count(*), min(created_at), now()
		FROM send_attempts
		WHERE chat_id = $1 AND created_at > now() - make_interval(secs => $2)`,
		chatID, window.Seconds()).Scan(&count, &oldest, &dbNow)
	if err != nil {
		return 0, time.Time{}, time.Time{}, fmt.Errorf("policy: count chat window: %w", err)
	}
	return count, derefTime(oldest), dbNow, nil
}

func countGlobalWindow(ctx context.Context, tx pgx.Tx, window time.Duration) (int, time.Time, time.Time, error) {
	var (
		count  int
		oldest *time.Time
		dbNow  time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT count(*), min(created_at), now()
		FROM send_attempts
		WHERE created_at > now() - make_interval(secs => $1)`,
		window.Seconds()).Scan(&count, &oldest, &dbNow)
	if err != nil {
		return 0, time.Time{}, time.Time{}, fmt.Errorf("policy: count global window: %w", err)
	}
	return count, derefTime(oldest), dbNow, nil
}

func retryAfter(oldest, dbNow time.Time, window time.Duration) time.Duration {
	if oldest.IsZero() {
		return window
	}
	remaining := window - dbNow.Sub(oldest)
	if remaining < 0 {
		return 0
	}
	return remaining
}

func derefTime(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return *value
}
