package db

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigrateUpDown(t *testing.T) {
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run the database migration integration test")
	}

	dbtest.Lock(t, dsn)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := sqlDB.PingContext(ctx); err != nil {
		t.Fatalf("ping database: %v", err)
	}

	dropSchema(t, dsn)
	t.Cleanup(func() { dropSchema(t, dsn) })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	if err := Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, table := range []string{"accounts", "chats", "messages", "events", "audit_log", "api_tokens",
		"telegram_sessions", "telegram_update_states", "telegram_channels", "telegram_access_hashes",
		"telegram_peers", "telegram_peer_phones", "telegram_peer_meta",
		"whatsapp_chats", "whatsapp_chat_aliases", "whatsapp_messages",
		"connector_outbox", "connector_event_cursors", "connector_send_results",
		"send_attempts", "contacts"} {
		if !tableExists(ctx, t, sqlDB, table) {
			t.Fatalf("table %s does not exist after migration", table)
		}
	}
	if !schemaExists(ctx, t, sqlDB, "wa_store") {
		t.Fatal("schema wa_store does not exist after migration")
	}
	for _, column := range []struct{ table, name string }{
		{"messages", "search_simple"},
		{"messages", "search_italian"},
		{"events", "source_seq"},
	} {
		if !columnExists(ctx, t, sqlDB, column.table, column.name) {
			t.Fatalf("column %s.%s does not exist after migration", column.table, column.name)
		}
	}

	_, err = sqlDB.ExecContext(ctx,
		`INSERT INTO accounts (id, connector, display_name, status) VALUES ($1, $2, $3, $4)`,
		"wa:test", "whatsapp", "Test Account", "connected")
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	_, err = sqlDB.ExecContext(ctx,
		`INSERT INTO chats (id, account_id, kind, title) VALUES ($1, $2, $3, $4)`,
		"wa:test:chat-1", "wa:test", "direct", "Test Chat")
	if err != nil {
		t.Fatalf("insert chat: %v", err)
	}
	_, err = sqlDB.ExecContext(ctx, `
		INSERT INTO messages (id, chat_id, account_id, native_id, sender_id, ts, direction, kind, text)
		VALUES ($1, $2, $3, $4, $5, now(), $6, $7, $8)`,
		"wa:test:msg-1", "wa:test:chat-1", "wa:test", "native-1", "wa:test", "incoming", "text", "hello")
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}

	// The (account_id, native_id) pair is the idempotency key.
	_, err = sqlDB.ExecContext(ctx, `
		INSERT INTO messages (id, chat_id, account_id, native_id, ts, direction, kind)
		VALUES ($1, $2, $3, $4, now(), $5, $6)`,
		"wa:test:msg-2", "wa:test:chat-1", "wa:test", "native-1", "incoming", "text")
	assertPgError(t, err, "23505")

	_, err = sqlDB.ExecContext(ctx,
		`INSERT INTO accounts (id, connector, display_name, status) VALUES ($1, $2, $3, $4)`,
		"wa:bad", "whatsapp", "Bad Status", "nope")
	assertPgError(t, err, "23514")

	if err := Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("second Migrate should be a no-op: %v", err)
	}

	if err := MigrateDown(ctx, dsn, logger); err != nil {
		t.Fatalf("MigrateDown: %v", err)
	}
	for _, table := range []string{"accounts", "chats", "messages", "events", "audit_log", "api_tokens",
		"telegram_sessions", "telegram_update_states", "telegram_channels", "telegram_access_hashes",
		"telegram_peers", "telegram_peer_phones", "telegram_peer_meta",
		"whatsapp_chats", "whatsapp_chat_aliases", "whatsapp_messages",
		"connector_outbox", "connector_event_cursors", "connector_send_results",
		"send_attempts", "contacts"} {
		if tableExists(ctx, t, sqlDB, table) {
			t.Fatalf("table %s still exists after rollback", table)
		}
	}

	if err := Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate after rollback: %v", err)
	}
}

func dropSchema(t *testing.T, dsn string) {
	t.Helper()
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open cleanup connection: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := sqlDB.ExecContext(ctx, `
		DROP TABLE IF EXISTS contacts, send_attempts, connector_send_results, connector_event_cursors, connector_outbox,
			telegram_peer_meta, telegram_peer_phones, telegram_peers, telegram_access_hashes,
			telegram_channels, telegram_update_states, telegram_sessions,
			whatsapp_messages, whatsapp_chat_aliases, whatsapp_chats,
			api_tokens, audit_log, events, messages, chats, accounts, goose_db_version CASCADE;
		DROP SCHEMA IF EXISTS wa_store CASCADE;
		DROP FUNCTION IF EXISTS set_updated_at() CASCADE;
		DROP FUNCTION IF EXISTS audit_log_immutable() CASCADE;
	`); err != nil {
		t.Fatalf("clean schema: %v", err)
	}
}

func tableExists(ctx context.Context, t *testing.T, sqlDB *sql.DB, table string) bool {
	t.Helper()
	var exists bool
	err := sqlDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = $1
		)`, table).Scan(&exists)
	if err != nil {
		t.Fatalf("check table %s: %v", table, err)
	}
	return exists
}

func schemaExists(ctx context.Context, t *testing.T, sqlDB *sql.DB, schema string) bool {
	t.Helper()
	var exists bool
	err := sqlDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.schemata
			WHERE schema_name = $1
		)`, schema).Scan(&exists)
	if err != nil {
		t.Fatalf("check schema %s: %v", schema, err)
	}
	return exists
}

func columnExists(ctx context.Context, t *testing.T, sqlDB *sql.DB, table, column string) bool {
	t.Helper()
	var exists bool
	err := sqlDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		)`, table, column).Scan(&exists)
	if err != nil {
		t.Fatalf("check column %s.%s: %v", table, column, err)
	}
	return exists
}

func assertPgError(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected Postgres error %s, got nil", code)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError, got %T: %v", err, err)
	}
	if pgErr.Code != code {
		t.Fatalf("Postgres error code = %s, want %s (%v)", pgErr.Code, code, err)
	}
}
