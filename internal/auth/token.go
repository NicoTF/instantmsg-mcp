// Package auth implements static bearer tokens: generation, hashed storage,
// verification and the HTTP middleware used by the MCP endpoint.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

const (
	// ScopeRead allows reading accounts, chats and messages.
	ScopeRead = "messaging:read"
	// ScopeSend is reserved for write tools in M2/M5.
	ScopeSend = "messaging:send"
	// ScopeMedia is reserved for media downloads in M4.
	ScopeMedia = "media:read"
	// ScopeAdmin is reserved for administrative operations in M5.
	ScopeAdmin = "admin"

	tokenPrefix    = "msgmcp_"
	idBytes        = 16
	secretBytes    = 32
	maxTokenLength = 256
)

// ErrInvalidToken is returned for malformed, unknown, revoked or expired
// tokens. It aliases the MCP SDK sentinel so RequireBearerToken maps it to 401.
var ErrInvalidToken = mcpauth.ErrInvalidToken

// ErrTokenNotFound is returned by Revoke when no token has the given id.
var ErrTokenNotFound = errors.New("token not found")

// ErrMissingScope is returned by CheckScope when the request token lacks a
// required scope.
var ErrMissingScope = errors.New("missing required scope")

// KnownScopes lists every scope the M1 binary accepts. Unknown scopes are
// rejected at token creation time.
var KnownScopes = []string{ScopeRead, ScopeSend, ScopeMedia, ScopeAdmin}

// IssuedToken is the result of Create. Raw is the only copy of the plaintext
// token and must be shown to the operator exactly once.
type IssuedToken struct {
	Raw       string
	ID        string
	Name      string
	Scopes    []string
	ExpiresAt time.Time
	// SecretHash is stored in Postgres; it is never printed by the CLI.
	SecretHash string
}

// ParseScopes parses a comma-separated scope list, trims whitespace, removes
// duplicates and validates each entry.
func ParseScopes(raw string) ([]string, error) {
	scopes := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		scope := strings.TrimSpace(part)
		if scope == "" {
			continue
		}
		if !slices.Contains(KnownScopes, scope) {
			return nil, fmt.Errorf("unknown scope %q (known: %s)", scope, strings.Join(KnownScopes, ", "))
		}
		if slices.Contains(scopes, scope) {
			continue
		}
		scopes = append(scopes, scope)
	}
	if len(scopes) == 0 {
		return nil, errors.New("at least one scope is required")
	}
	return scopes, nil
}

// ValidateScopes verifies that scopes is non-empty and contains only known
// values.
func ValidateScopes(scopes []string) error {
	if len(scopes) == 0 {
		return errors.New("at least one scope is required")
	}
	for _, scope := range scopes {
		if !slices.Contains(KnownScopes, scope) {
			return fmt.Errorf("unknown scope %q", scope)
		}
	}
	return nil
}

// HasScope reports whether scopes contains scope.
func HasScope(scopes []string, scope string) bool {
	return slices.Contains(scopes, scope)
}

// NewToken generates an id and secret, hashes the secret and computes the
// expiry. now is injectable for tests.
func NewToken(name string, scopes []string, ttl time.Duration, now time.Time) (IssuedToken, error) {
	if ttl <= 0 {
		return IssuedToken{}, errors.New("ttl must be positive")
	}
	if err := ValidateScopes(scopes); err != nil {
		return IssuedToken{}, err
	}

	idRaw := make([]byte, idBytes)
	if _, err := rand.Read(idRaw); err != nil {
		return IssuedToken{}, fmt.Errorf("generate token id: %w", err)
	}
	secretRaw := make([]byte, secretBytes)
	if _, err := rand.Read(secretRaw); err != nil {
		return IssuedToken{}, fmt.Errorf("generate token secret: %w", err)
	}

	id := hex.EncodeToString(idRaw)
	secret := base64.RawURLEncoding.EncodeToString(secretRaw)
	return IssuedToken{
		Raw:        tokenPrefix + id + "_" + secret,
		ID:         id,
		Name:       name,
		Scopes:     slices.Clone(scopes),
		ExpiresAt:  now.UTC().Add(ttl),
		SecretHash: HashSecret(secret),
	}, nil
}

// ParseToken splits and validates a raw token, returning its public id and
// secret. The secret may contain base64url underscores, so only the first
// separator after the fixed prefix is significant.
func ParseToken(raw string) (id, secret string, err error) {
	if len(raw) == 0 || len(raw) > maxTokenLength {
		return "", "", fmt.Errorf("malformed token: %w", ErrInvalidToken)
	}
	rest, ok := strings.CutPrefix(raw, tokenPrefix)
	if !ok {
		return "", "", fmt.Errorf("malformed token: %w", ErrInvalidToken)
	}
	id, secret, ok = strings.Cut(rest, "_")
	if !ok || len(id) != idBytes*2 || len(secret) == 0 {
		return "", "", fmt.Errorf("malformed token: %w", ErrInvalidToken)
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", "", fmt.Errorf("malformed token: %w", ErrInvalidToken)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(decoded) != secretBytes {
		return "", "", fmt.Errorf("malformed token: %w", ErrInvalidToken)
	}
	return id, secret, nil
}

// HashSecret returns the hex SHA-256 digest of a token secret. Tokens have 256
// bits of entropy, so a fast hash is appropriate; no password stretching is
// needed.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
