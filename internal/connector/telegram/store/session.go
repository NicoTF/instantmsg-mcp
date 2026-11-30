package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/gotd/td/session"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const sessionAAD = "telegram-session-v1"

// SessionStorage encrypts the gotd session with AES-256-GCM before writing it
// to Postgres. The auth key grants full account access, so plaintext is never
// persisted and never logged.
type SessionStorage struct {
	pool      *pgxpool.Pool
	accountID string
	gcm       cipher.AEAD
	keyID     string
	aad       []byte
}

func newSessionStorage(pool *pgxpool.Pool, accountID string, key []byte) (*SessionStorage, error) {
	if len(key) != 32 {
		return nil, errors.New("telegram session key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create session cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create session GCM: %w", err)
	}
	sum := sha256.Sum256(key)
	return &SessionStorage{
		pool:      pool,
		accountID: accountID,
		gcm:       gcm,
		keyID:     hex.EncodeToString(sum[:8]),
		aad:       []byte(accountID + "|" + sessionAAD),
	}, nil
}

// LoadSession implements session.Storage.
func (s *SessionStorage) LoadSession(ctx context.Context) ([]byte, error) {
	var keyID string
	var nonce, ciphertext []byte
	err := s.pool.QueryRow(ctx, `
		SELECT key_id, nonce, ciphertext FROM telegram_sessions WHERE account_id = $1`,
		s.accountID).Scan(&keyID, &nonce, &ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, session.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load telegram session: %w", err)
	}
	if keyID != s.keyID {
		return nil, errors.New("telegram session was encrypted with a different session key")
	}
	plaintext, err := s.gcm.Open(nil, nonce, ciphertext, s.aad)
	if err != nil {
		return nil, errors.New("decrypt telegram session: authentication failed")
	}
	return plaintext, nil
}

// StoreSession implements session.Storage.
func (s *SessionStorage) StoreSession(ctx context.Context, data []byte) error {
	nonce := make([]byte, s.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("generate session nonce: %w", err)
	}
	ciphertext := s.gcm.Seal(nil, nonce, data, s.aad)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO telegram_sessions (account_id, key_id, nonce, ciphertext)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (account_id) DO UPDATE
		SET key_id = EXCLUDED.key_id,
		    nonce = EXCLUDED.nonce,
		    ciphertext = EXCLUDED.ciphertext,
		    updated_at = now()`,
		s.accountID, s.keyID, nonce, ciphertext)
	if err != nil {
		return fmt.Errorf("store telegram session: %w", err)
	}
	return nil
}
