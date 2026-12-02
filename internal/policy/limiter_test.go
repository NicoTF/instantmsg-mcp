package policy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

func setupLimiter(t *testing.T) *PostgresLimiter {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run the limiter integration test")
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
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM send_attempts`)
	})
	return NewLimiter(pool)
}

func perChatLimit(count int, unit time.Duration) Limits {
	return Limits{PerChat: Window{Count: count, Every: unit}}
}

func TestLimiterPerChat(t *testing.T) {
	limiter := setupLimiter(t)
	ctx := context.Background()
	limits := perChatLimit(1, time.Minute)
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:alice", "k1"); err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:alice", "k2")
	var limitErr *LimitError
	if !errors.As(err, &limitErr) || limitErr.Reason != ReasonChatLimit {
		t.Fatalf("second reserve error = %v, want chat_limit", err)
	}
	if limitErr.RetryAfter <= 0 || limitErr.RetryAfter > time.Minute {
		t.Fatalf("retry after = %s", limitErr.RetryAfter)
	}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:bob", "k3"); err != nil {
		t.Fatalf("other chat reserve: %v", err)
	}
}

func TestLimiterGlobal(t *testing.T) {
	limiter := setupLimiter(t)
	ctx := context.Background()
	limits := Limits{Global: Window{Count: 2, Every: time.Hour}}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "k1"); err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:b", "k2"); err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	err := limiter.Reserve(ctx, limits, "tg:personal", "tg:personal:user:1", "k3")
	var limitErr *LimitError
	if !errors.As(err, &limitErr) || limitErr.Reason != ReasonGlobalLimit {
		t.Fatalf("third reserve error = %v, want global_limit", err)
	}
}

func TestLimiterNewRecipients(t *testing.T) {
	limiter := setupLimiter(t)
	ctx := context.Background()
	zero := 1
	limits := Limits{NewRecipientsPerDay: &zero}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "k1"); err != nil {
		t.Fatalf("first recipient: %v", err)
	}
	err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:b", "k2")
	var limitErr *LimitError
	if !errors.As(err, &limitErr) || limitErr.Reason != ReasonNewRecipient {
		t.Fatalf("new recipient error = %v", err)
	}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "k3"); err != nil {
		t.Fatalf("existing recipient should be allowed: %v", err)
	}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "k3"); err != nil {
		t.Fatalf("duplicate idempotency key should be allowed: %v", err)
	}
}

func TestLimiterDuplicateKeySkipsLimits(t *testing.T) {
	limiter := setupLimiter(t)
	ctx := context.Background()
	limits := perChatLimit(1, time.Minute)
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "same-key"); err != nil {
		t.Fatalf("first reserve: %v", err)
	}
	if err := limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", "same-key"); err != nil {
		t.Fatalf("duplicate reserve should bypass limits: %v", err)
	}
}

func TestLimiterConcurrentReserve(t *testing.T) {
	limiter := setupLimiter(t)
	limits := perChatLimit(1, time.Minute)
	var wg sync.WaitGroup
	results := make([]error, 5)
	for i := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			results[index] = limiter.Reserve(ctx, limits, "wa:main", "wa:main:a", fmt.Sprintf("key-%d", index))
		}(i)
	}
	wg.Wait()

	var success, limited int
	for _, err := range results {
		var limitErr *LimitError
		switch {
		case err == nil:
			success++
		case errors.As(err, &limitErr):
			limited++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if success != 1 || limited != 4 {
		t.Fatalf("success = %d, limited = %d, want 1/4", success, limited)
	}
}
