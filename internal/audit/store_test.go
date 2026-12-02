package audit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

func TestAuditStoreAppendOnly(t *testing.T) {
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run the audit store integration test")
	}
	dbtest.Lock(t, dsn)
	dbtest.Reset(t, dsn)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)

	store := NewStore(pool)
	entry := Entry{
		TokenID:     "token-1",
		Tool:        "send_message",
		ArgsHash:    "abc",
		ArgsPreview: Preview(map[string]any{"chat_id": "wa:main:alice", "text_length": 5}),
		AccountID:   "wa:main",
		ChatID:      "wa:main:alice",
		Outcome:     OutcomeAllowed,
		TraceID:     "trace-1",
	}
	if err := store.Append(ctx, entry); err != nil {
		t.Fatalf("Append: %v", err)
	}

	var (
		tool    string
		outcome string
		preview []byte
		traceID string
	)
	if err := pool.QueryRow(ctx, `
		SELECT tool, outcome, args_preview, trace_id FROM audit_log LIMIT 1`).
		Scan(&tool, &outcome, &preview, &traceID); err != nil {
		t.Fatalf("query audit row: %v", err)
	}
	if tool != "send_message" || outcome != "allowed" || traceID != "trace-1" {
		t.Fatalf("row = %s/%s/%s", tool, outcome, traceID)
	}

	if _, err := pool.Exec(ctx, `UPDATE audit_log SET outcome = 'error'`); err == nil {
		t.Fatal("UPDATE audit_log should be rejected")
	}
	_, err = pool.Exec(ctx, `DELETE FROM audit_log`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("DELETE audit_log error = %v, want P0001", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&count); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("audit rows = %d, want 1", count)
	}
}
