package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNewTokenRoundTrip(t *testing.T) {
	now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	issued, err := NewToken("agent", []string{ScopeRead}, 90*24*time.Hour, now)
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	if !strings.HasPrefix(issued.Raw, "msgmcp_") {
		t.Fatalf("raw token %q does not have the expected prefix", issued.Raw)
	}
	if issued.ID == "" || len(issued.SecretHash) != 64 {
		t.Fatalf("issued token has id=%q hash length=%d", issued.ID, len(issued.SecretHash))
	}
	if want := now.Add(90 * 24 * time.Hour); !issued.ExpiresAt.Equal(want) {
		t.Fatalf("expiry = %s, want %s", issued.ExpiresAt, want)
	}

	id, secret, err := ParseToken(issued.Raw)
	if err != nil {
		t.Fatalf("ParseToken: %v", err)
	}
	if id != issued.ID {
		t.Fatalf("id = %q, want %q", id, issued.ID)
	}
	if got := HashSecret(secret); got != issued.SecretHash {
		t.Fatalf("hash mismatch: %q != %q", got, issued.SecretHash)
	}
}

func TestParseTokenRejectsMalformedValues(t *testing.T) {
	tests := []string{
		"",
		"token",
		"msgmcp_",
		"msgmcp_deadbeef_deadbeef",
		"msgmcp_" + strings.Repeat("0", 32) + "_",
		"msgmcp_" + strings.Repeat("z", 32) + "_" + strings.Repeat("a", 43),
		"msgmcp_" + strings.Repeat("0", 32) + "_short",
		"msgmcp_" + strings.Repeat("0", 32) + "_" + strings.Repeat("a", 500),
	}
	for _, raw := range tests {
		if _, _, err := ParseToken(raw); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ParseToken(%q) error = %v, want ErrInvalidToken", raw, err)
		}
	}
}

func TestParseScopes(t *testing.T) {
	scopes, err := ParseScopes(" messaging:read, messaging:send ,messaging:read ")
	if err != nil {
		t.Fatalf("ParseScopes: %v", err)
	}
	if len(scopes) != 2 || scopes[0] != ScopeRead || scopes[1] != ScopeSend {
		t.Fatalf("scopes = %v, want [messaging:read messaging:send]", scopes)
	}

	for _, raw := range []string{"", " ", "unknown", "messaging:read,unknown"} {
		if _, err := ParseScopes(raw); err == nil {
			t.Errorf("ParseScopes(%q) succeeded, want error", raw)
		}
	}
}

func TestNewTokenValidation(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name   string
		scopes []string
		ttl    time.Duration
	}{
		{name: "no scopes", ttl: time.Hour},
		{name: "unknown scope", scopes: []string{"nope"}, ttl: time.Hour},
		{name: "zero ttl", scopes: []string{ScopeRead}},
		{name: "negative ttl", scopes: []string{ScopeRead}, ttl: -time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewToken("", tc.scopes, tc.ttl, now); err == nil {
				t.Fatal("NewToken succeeded, want error")
			}
		})
	}
}

func TestCheckScope(t *testing.T) {
	req := &mcp.CallToolRequest{
		Extra: &mcp.RequestExtra{TokenInfo: &mcpauth.TokenInfo{Scopes: []string{ScopeRead}}},
	}
	if err := CheckScope(context.Background(), req, ScopeRead); err != nil {
		t.Fatalf("CheckScope(read): %v", err)
	}
	if err := CheckScope(context.Background(), req, ScopeSend); !errors.Is(err, ErrMissingScope) {
		t.Fatalf("CheckScope(send) = %v, want ErrMissingScope", err)
	}
	if err := CheckScope(context.Background(), nil, ScopeRead); !errors.Is(err, ErrMissingScope) {
		t.Fatalf("CheckScope(nil) = %v, want ErrMissingScope", err)
	}
}
