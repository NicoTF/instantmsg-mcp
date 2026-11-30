// Package store persists the Telegram connector state in Postgres: the
// encrypted session, update checkpoints, peer access hashes, the event outbox
// and send idempotency results.
package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the Postgres-backed state of one connector account.
type Store struct {
	pool      *pgxpool.Pool
	accountID string
}

// New returns a store for accountID.
func New(pool *pgxpool.Pool, accountID string) *Store {
	return &Store{pool: pool, accountID: accountID}
}

// AccountID returns the account this store belongs to.
func (s *Store) AccountID() string { return s.accountID }

// EnsureAccount inserts the account row when it does not exist yet. It never
// overwrites the display name or status: those are managed by SetAccountStatus.
func (s *Store) EnsureAccount(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO accounts (id, connector, display_name, status)
		VALUES ($1, 'telegram', '', 'offline')
		ON CONFLICT (id) DO UPDATE SET connector = EXCLUDED.connector, updated_at = now()`,
		s.accountID)
	if err != nil {
		return fmt.Errorf("ensure telegram account: %w", err)
	}
	return nil
}

// SetAccountStatus persists the account status, display name and capabilities.
func (s *Store) SetAccountStatus(ctx context.Context, status, displayName string, capabilities any) error {
	if capabilities == nil {
		capabilities = map[string]any{}
	}
	encoded, err := json.Marshal(capabilities)
	if err != nil {
		return fmt.Errorf("encode telegram capabilities: %w", err)
	}
	command, err := s.pool.Exec(ctx, `
		UPDATE accounts
		SET status = $2, display_name = $3, capabilities = $4, updated_at = now()
		WHERE id = $1`,
		s.accountID, status, displayName, string(encoded))
	if err != nil {
		return fmt.Errorf("update telegram account: %w", err)
	}
	if command.RowsAffected() == 0 {
		return fmt.Errorf("update telegram account: account %q does not exist", s.accountID)
	}
	return nil
}

// Session returns the encrypted session storage.
func (s *Store) Session(key []byte) (*SessionStorage, error) {
	return newSessionStorage(s.pool, s.accountID, key)
}

// State returns the updates manager state storage.
func (s *Store) State() *StateStorage {
	return &StateStorage{pool: s.pool, accountID: s.accountID}
}

// Peers returns the peer storage.
func (s *Store) Peers() *PeerStorage {
	return &PeerStorage{pool: s.pool, accountID: s.accountID}
}

// Outbox returns the connector event outbox.
func (s *Store) Outbox() *Outbox {
	return &Outbox{pool: s.pool, accountID: s.accountID}
}

// Idempotency returns the send idempotency store.
func (s *Store) Idempotency() *Idempotency {
	return &Idempotency{pool: s.pool, accountID: s.accountID}
}
