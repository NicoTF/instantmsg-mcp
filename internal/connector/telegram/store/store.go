// Package store persists the Telegram connector state in Postgres: the
// encrypted session, update checkpoints and peer access hashes. The event
// outbox, send idempotency results and account row are shared with the other
// connectors in internal/connector/persistence.
package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
)

const connectorName = "telegram"

// Store is the Postgres-backed state of one connector account.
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

// EnsureAccount inserts the account row when it does not exist yet. It never
// overwrites the display name or status: those are managed by SetAccountStatus.
func (s *Store) EnsureAccount(ctx context.Context) error {
	return persistence.EnsureAccount(ctx, s.pool, s.accountID, connectorName)
}

// SetAccountStatus persists the account status, display name and capabilities.
func (s *Store) SetAccountStatus(ctx context.Context, status, displayName string, capabilities any) error {
	return persistence.SetAccountStatus(ctx, s.pool, s.accountID, connectorName, status, displayName, capabilities)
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
func (s *Store) Outbox() *persistence.Outbox { return s.outbox }

// Idempotency returns the send idempotency store.
func (s *Store) Idempotency() *persistence.Idempotency { return s.idem }
