package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/telegram/peers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PeerStorage persists peer access hashes. Telegram invalidates cached peers
// on restart unless their access hash is available, so this must survive the
// process.
type PeerStorage struct {
	pool      *pgxpool.Pool
	accountID string
}

var _ peers.Storage = (*PeerStorage)(nil)

// Save implements peers.Storage.
func (s *PeerStorage) Save(ctx context.Context, key peers.Key, value peers.Value) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO telegram_peers (account_id, prefix, peer_id, access_hash)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (account_id, prefix, peer_id) DO UPDATE
		SET access_hash = EXCLUDED.access_hash, updated_at = now()`,
		s.accountID, key.Prefix, key.ID, value.AccessHash)
	if err != nil {
		return fmt.Errorf("save telegram peer: %w", err)
	}
	return nil
}

// Find implements peers.Storage.
func (s *PeerStorage) Find(ctx context.Context, key peers.Key) (peers.Value, bool, error) {
	var accessHash int64
	err := s.pool.QueryRow(ctx, `
		SELECT access_hash FROM telegram_peers
		WHERE account_id = $1 AND prefix = $2 AND peer_id = $3`,
		s.accountID, key.Prefix, key.ID).Scan(&accessHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return peers.Value{}, false, nil
	}
	if err != nil {
		return peers.Value{}, false, fmt.Errorf("find telegram peer: %w", err)
	}
	return peers.Value{AccessHash: accessHash}, true, nil
}

// SavePhone implements peers.Storage.
func (s *PeerStorage) SavePhone(ctx context.Context, phone string, key peers.Key) error {
	value, found, err := s.Find(ctx, key)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("save telegram peer phone: peer %s/%d not found", key.Prefix, key.ID)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO telegram_peer_phones (account_id, phone, prefix, peer_id, access_hash)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (account_id, phone) DO UPDATE
		SET prefix = EXCLUDED.prefix, peer_id = EXCLUDED.peer_id,
		    access_hash = EXCLUDED.access_hash, updated_at = now()`,
		s.accountID, phone, key.Prefix, key.ID, value.AccessHash)
	if err != nil {
		return fmt.Errorf("save telegram peer phone: %w", err)
	}
	return nil
}

// FindPhone implements peers.Storage.
func (s *PeerStorage) FindPhone(ctx context.Context, phone string) (peers.Key, peers.Value, bool, error) {
	var key peers.Key
	var accessHash int64
	err := s.pool.QueryRow(ctx, `
		SELECT prefix, peer_id, access_hash FROM telegram_peer_phones
		WHERE account_id = $1 AND phone = $2`, s.accountID, phone).
		Scan(&key.Prefix, &key.ID, &accessHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return peers.Key{}, peers.Value{}, false, nil
	}
	if err != nil {
		return peers.Key{}, peers.Value{}, false, fmt.Errorf("find telegram peer phone: %w", err)
	}
	return key, peers.Value{AccessHash: accessHash}, true, nil
}

// GetContactsHash implements peers.Storage.
func (s *PeerStorage) GetContactsHash(ctx context.Context) (int64, error) {
	var hash int64
	err := s.pool.QueryRow(ctx, `
		SELECT contacts_hash FROM telegram_peer_meta WHERE account_id = $1`, s.accountID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get telegram contacts hash: %w", err)
	}
	return hash, nil
}

// SaveContactsHash implements peers.Storage.
func (s *PeerStorage) SaveContactsHash(ctx context.Context, hash int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO telegram_peer_meta (account_id, contacts_hash)
		VALUES ($1, $2)
		ON CONFLICT (account_id) DO UPDATE
		SET contacts_hash = EXCLUDED.contacts_hash, updated_at = now()`,
		s.accountID, hash)
	if err != nil {
		return fmt.Errorf("save telegram contacts hash: %w", err)
	}
	return nil
}
