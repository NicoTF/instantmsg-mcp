package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
)

const defaultTokenTTL = "2160h" // 90 days

//nolint:gosec // usage text, not credentials
const tokenUsage = `Usage:
  msgmcp token create [--name N] [--scopes messaging:read] [--ttl 90d] [--config path]
  msgmcp token revoke [--config path] <id-or-token>

Tokens are printed once by "create" and stored only as a hash.
`

func runToken(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, tokenUsage)
		return 2
	}
	switch args[0] {
	case "create":
		return runTokenCreate(ctx, args[1:], stdout, stderr)
	case "revoke":
		return runTokenRevoke(ctx, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "msgmcp token: unknown subcommand %q\n\n%s", args[0], tokenUsage)
		return 2
	}
}

func runTokenCreate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("token create", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	name := fs.String("name", "", "human-readable token name")
	scopesRaw := fs.String("scopes", auth.ScopeRead, "comma-separated scopes")
	ttlRaw := fs.String("ttl", defaultTokenTTL, "token lifetime (for example 90d or 2160h)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	scopes, err := auth.ParseScopes(*scopesRaw)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp token create: %v\n", err)
		return 2
	}
	ttl, err := parseTTL(*ttlRaw)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp token create: %v\n", err)
		return 2
	}

	cfg, _, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp: %v\n", err)
		return 1
	}
	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp token create: %v\n", err)
		return 1
	}
	defer pool.Close()

	issued, err := auth.NewStore(pool).Create(ctx, auth.CreateParams{
		Name:   *name,
		Scopes: scopes,
		TTL:    ttl,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp token create: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "token: %s\nid: %s\nscopes: %s\nexpires_at: %s\n",
		issued.Raw,
		issued.ID,
		strings.Join(issued.Scopes, ","),
		issued.ExpiresAt.UTC().Format(time.RFC3339),
	)
	return 0
}

func runTokenRevoke(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("token revoke", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		_, _ = fmt.Fprint(stderr, tokenUsage)
		return 2
	}
	target := fs.Arg(0)

	cfg, _, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp: %v\n", err)
		return 1
	}
	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp token revoke: %v\n", err)
		return 1
	}
	defer pool.Close()

	if err := auth.NewStore(pool).Revoke(ctx, target); err != nil {
		if errors.Is(err, auth.ErrTokenNotFound) {
			_, _ = fmt.Fprintln(stderr, "msgmcp token revoke: token not found")
			return 1
		}
		_, _ = fmt.Fprintf(stderr, "msgmcp token revoke: %v\n", err)
		return 1
	}

	id := target
	if parsed, _, parseErr := auth.ParseToken(target); parseErr == nil {
		id = parsed
	}
	_, _ = fmt.Fprintf(stdout, "revoked %s\n", id)
	return 0
}

// parseTTL accepts Go durations and the day suffix used in PLAN.md (90d).
func parseTTL(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, errors.New("ttl is required")
	}
	if strings.HasSuffix(value, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(value, "d"))
		if err != nil || days <= 0 || days > 36500 {
			return 0, errors.New("ttl must be a positive duration (for example 90d or 2160h)")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	ttl, err := time.ParseDuration(value)
	if err != nil || ttl <= 0 {
		return 0, errors.New("ttl must be a positive duration (for example 90d or 2160h)")
	}
	return ttl, nil
}
