package whatsapp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrAccountLocked is returned when another process already holds the
// singleton lock of an account.
var ErrAccountLocked = errors.New("another WhatsApp connector instance is running for this account")

// AccountLock is the Postgres session advisory lock that guarantees one
// connector process per account session. whatsmeow knocks out a duplicated
// connection (events.StreamReplaced), so the lock must be taken before the
// websocket is opened.
type AccountLock struct {
	conn *pgx.Conn
	key  int64
}

// AcquireAccountLock connects with dsn and takes the account advisory lock. It
// fails closed with ErrAccountLocked when another process owns it.
func AcquireAccountLock(ctx context.Context, dsn, accountID string) (*AccountLock, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect for account lock: %w", err)
	}
	key := advisoryLockKey(accountID)
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).
		Scan(&acquired); err != nil {
		_ = conn.Close(context.Background())
		return nil, fmt.Errorf("acquire account lock: %w", err)
	}
	if !acquired {
		_ = conn.Close(context.Background())
		return nil, ErrAccountLocked
	}
	return &AccountLock{conn: conn, key: key}, nil
}

// Close releases the lock and its connection.
func (l *AccountLock) Close(ctx context.Context) error {
	if l == nil || l.conn == nil {
		return nil
	}
	unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := l.conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, l.key); err != nil {
		_ = l.conn.Close(unlockCtx)
		return fmt.Errorf("release account lock: %w", err)
	}
	return l.conn.Close(unlockCtx)
}

// advisoryLockKey derives a stable int64 key from the account id. It is in a
// different namespace than the integration-test lock.
func advisoryLockKey(accountID string) int64 {
	sum := sha256.Sum256([]byte("msgmcp:wa:" + accountID))
	return int64(binary.BigEndian.Uint64(sum[:8])) //nolint:gosec // advisory lock key, not a size
}
