// Package dbtest contains helpers for Postgres integration tests.
package dbtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// advisoryLockID serializes integration tests that reset the shared schema of
// the test database.
const advisoryLockID int64 = 0x6d73676d6370 // "msgmcp"

// Lock takes a Postgres advisory lock for the duration of the test. Tests in
// different packages share one test database, so schema resets must not run
// concurrently.
func Lock(t testing.TB, dsn string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("dbtest: connect: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockID); err != nil {
		_ = conn.Close(context.Background())
		t.Fatalf("dbtest: advisory lock: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = conn.Exec(cleanupCtx, `SELECT pg_advisory_unlock($1)`, advisoryLockID)
		_ = conn.Close(cleanupCtx)
	})
}
