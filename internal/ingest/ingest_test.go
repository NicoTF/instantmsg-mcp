package ingest_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
	"github.com/NicoTF/instantmsg-mcp/internal/ingest"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

const ingestLockID int64 = 0x6d73676d637033

type countingNotifier struct {
	ch chan struct{}
}

func (n *countingNotifier) NotifyEvent(string, string, string) {
	select {
	case n.ch <- struct{}{}:
	default:
	}
}

func setup(t *testing.T) (*pgxpool.Pool, *connector.Registry, func()) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run ingester integration tests")
	}
	dbtest.Lock(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn, 6)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE contacts, events, messages, chats, accounts CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	connection, stop, err := connectorsdk.DialInProcess(ctx, fake.New())
	if err != nil {
		t.Fatalf("DialInProcess: %v", err)
	}
	registry, err := connector.NewRegistry(connector.Entry{
		AccountID: fake.AccountID,
		Client:    connectorsdk.NewClient(connection),
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return pool, registry, stop
}

func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition was not met before the deadline")
}

func TestIngesterConsumesFixtures(t *testing.T) {
	pool, registry, stop := setup(t)
	defer stop()
	notifier := &countingNotifier{ch: make(chan struct{}, 16)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ingester := ingest.New(pool, registry, ingest.Options{
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		Notifier:            notifier,
		ContactSyncInterval: time.Hour,
	})
	runErr := make(chan error, 1)
	go func() { runErr <- ingester.Run(ctx) }()

	waitFor(t, func() bool {
		var count int
		_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM messages`).Scan(&count)
		return count >= 141
	})

	var (
		accounts, chats, messages, events, contacts int
	)
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM accounts`).Scan(&accounts); err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM chats`).Scan(&chats); err != nil {
		t.Fatalf("count chats: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM messages`).Scan(&messages); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM events`).Scan(&events); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM contacts`).Scan(&contacts); err != nil {
		t.Fatalf("count contacts: %v", err)
	}
	if accounts != 1 || chats != 3 || messages != 141 {
		t.Fatalf("accounts=%d chats=%d messages=%d", accounts, chats, messages)
	}
	if events == 0 {
		t.Fatal("no events were ingested")
	}
	if contacts != 4 {
		t.Fatalf("contacts = %d, want 4", contacts)
	}
	select {
	case <-notifier.ch:
	case <-time.After(time.Second):
		t.Fatal("notifier was not called")
	}

	// A search over ingested fixtures works without a connector round trip.
	var found int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM messages
		WHERE search_simple @@ websearch_to_tsquery('simple', 'fixture')`).Scan(&found); err != nil {
		t.Fatalf("search fixtures: %v", err)
	}
	if found == 0 {
		t.Fatal("full-text index is empty")
	}

	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("ingester run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ingester did not stop")
	}
}

func TestIngesterStaysInStandbyWhileLockHeld(t *testing.T) {
	pool, registry, stop := setup(t)
	defer stop()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, ingestLockID); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	release := func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, ingestLockID)
		conn.Release()
	}
	defer release()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ingester := ingest.New(pool, registry, ingest.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	go func() { _ = ingester.Run(runCtx) }()

	time.Sleep(500 * time.Millisecond)
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM messages`).Scan(&count); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if count != 0 {
		t.Fatalf("standby ingester wrote %d messages", count)
	}
}
