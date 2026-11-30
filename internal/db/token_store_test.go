package db

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

func TestTokenStore(t *testing.T) {
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run the token store integration test")
	}

	dbtest.Lock(t, dsn)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dropSchema(t, dsn)
	t.Cleanup(func() { dropSchema(t, dsn) })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	pool, err := Open(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)

	store := auth.NewStore(pool)
	issued, err := store.Create(ctx, auth.CreateParams{
		Name:   "integration",
		Scopes: []string{auth.ScopeRead},
		TTL:    time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	info, err := store.Verify(ctx, issued.Raw)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if info.UserID != issued.ID || len(info.Scopes) != 1 || info.Scopes[0] != auth.ScopeRead {
		t.Fatalf("token info = %+v", info)
	}

	var storedHash string
	var scopes []string
	if err := pool.QueryRow(ctx, `SELECT secret_hash, scopes FROM api_tokens WHERE id = $1`, issued.ID).Scan(&storedHash, &scopes); err != nil {
		t.Fatalf("query token: %v", err)
	}
	if storedHash == issued.Raw || strings.Contains(storedHash, issued.Raw) {
		t.Fatal("database stores the plaintext token")
	}
	if len(storedHash) != 64 {
		t.Fatalf("secret_hash length = %d, want 64", len(storedHash))
	}
	if len(scopes) != 1 || scopes[0] != auth.ScopeRead {
		t.Fatalf("scopes = %v", scopes)
	}

	if err := store.Revoke(ctx, issued.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := store.Verify(ctx, issued.Raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("Verify after revoke = %v, want ErrInvalidToken", err)
	}

	expired, err := store.Create(ctx, auth.CreateParams{Scopes: []string{auth.ScopeRead}, TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create expired fixture: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE api_tokens SET expires_at = now() - interval '1 hour' WHERE id = $1`, expired.ID); err != nil {
		t.Fatalf("expire token: %v", err)
	}
	if _, err := store.Verify(ctx, expired.Raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("Verify expired = %v, want ErrInvalidToken", err)
	}

	revokedByToken, err := store.Create(ctx, auth.CreateParams{Scopes: []string{auth.ScopeRead}, TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create revoke-by-token fixture: %v", err)
	}
	if err := store.Revoke(ctx, revokedByToken.Raw); err != nil {
		t.Fatalf("Revoke by raw token: %v", err)
	}
	if _, err := store.Verify(ctx, revokedByToken.Raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("Verify after raw revoke = %v, want ErrInvalidToken", err)
	}

	if err := store.Revoke(ctx, "missing"); !errors.Is(err, auth.ErrTokenNotFound) {
		t.Fatalf("Revoke(missing) = %v, want ErrTokenNotFound", err)
	}
}
