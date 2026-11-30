package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// dummyHash is compared against when a token id does not exist, so the
// not-found path performs the same work as a wrong-secret path.
const dummyHash = "0000000000000000000000000000000000000000000000000000000000000000"

// CreateParams configures a new token.
type CreateParams struct {
	Name   string
	Scopes []string
	TTL    time.Duration
}

// Store persists API tokens in Postgres.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewStore creates a token store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, now: time.Now}
}

// Create generates a token, stores only its secret hash and returns the
// plaintext once.
func (s *Store) Create(ctx context.Context, params CreateParams) (IssuedToken, error) {
	if s.pool == nil {
		return IssuedToken{}, errors.New("auth: nil database pool")
	}
	token, err := NewToken(params.Name, params.Scopes, params.TTL, s.now())
	if err != nil {
		return IssuedToken{}, err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO api_tokens (id, name, secret_hash, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		token.ID, token.Name, token.SecretHash, token.Scopes, token.ExpiresAt)
	if err != nil {
		return IssuedToken{}, fmt.Errorf("insert api token: %w", err)
	}
	return token, nil
}

// Verify authenticates a raw token. All failures that mean "the token is not
// usable" wrap ErrInvalidToken; database failures are returned as-is so the
// HTTP middleware can answer 500 instead of 401.
func (s *Store) Verify(ctx context.Context, raw string) (*TokenInfo, error) {
	if s.pool == nil {
		return nil, errors.New("auth: nil database pool")
	}
	id, secret, err := ParseToken(raw)
	if err != nil {
		return nil, err
	}

	var (
		name       string
		secretHash string
		scopes     []string
		expiresAt  time.Time
		revokedAt  pgtype.Timestamptz
	)
	err = s.pool.QueryRow(ctx, `
		SELECT name, secret_hash, scopes, expires_at, revoked_at
		FROM api_tokens
		WHERE id = $1`, id).
		Scan(&name, &secretHash, &scopes, &expiresAt, &revokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = subtle.ConstantTimeCompare([]byte(HashSecret(secret)), []byte(dummyHash)) // timing equalization only
		return nil, fmt.Errorf("unknown token: %w", ErrInvalidToken)
	}
	if err != nil {
		return nil, fmt.Errorf("load api token: %w", err)
	}

	if subtle.ConstantTimeCompare([]byte(HashSecret(secret)), []byte(secretHash)) != 1 {
		return nil, fmt.Errorf("wrong token secret: %w", ErrInvalidToken)
	}
	if revokedAt.Valid || !expiresAt.After(s.now()) {
		return nil, fmt.Errorf("expired or revoked token: %w", ErrInvalidToken)
	}

	return &mcpauth.TokenInfo{
		Scopes:     append([]string(nil), scopes...),
		Expiration: expiresAt,
		UserID:     id,
		Extra:      map[string]any{"name": name},
	}, nil
}

// Revoke invalidates a token by id. It accepts either the public id or the
// full raw token, and is idempotent when the token is already revoked.
func (s *Store) Revoke(ctx context.Context, idOrToken string) error {
	if s.pool == nil {
		return errors.New("auth: nil database pool")
	}
	id := strings.TrimSpace(idOrToken)
	if strings.HasPrefix(id, tokenPrefix) {
		parsedID, _, err := ParseToken(id)
		if err != nil {
			return err
		}
		id = parsedID
	}
	if id == "" {
		return errors.New("token id is required")
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE api_tokens
		SET revoked_at = COALESCE(revoked_at, now())
		WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("revoke api token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTokenNotFound
	}
	return nil
}
