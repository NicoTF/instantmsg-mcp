package auth

import (
	"context"
	"fmt"
	"strings"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// Chain routes static M1 bearer tokens and OAuth JWT access tokens to their
// respective verifiers. A token with the static prefix never reaches the OAuth
// verifier and vice versa.
type Chain struct {
	static Verifier
	oauth  Verifier
}

// NewChain builds a verifier chain. Either side may be nil.
func NewChain(static, oauth Verifier) *Chain {
	return &Chain{static: static, oauth: oauth}
}

// Verify implements Verifier.
func (c *Chain) Verify(ctx context.Context, raw string) (*mcpauth.TokenInfo, error) {
	if c == nil {
		return nil, fmt.Errorf("authentication not configured: %w", ErrInvalidToken)
	}
	if strings.HasPrefix(raw, tokenPrefix) {
		if c.static == nil {
			return nil, fmt.Errorf("static tokens are disabled: %w", ErrInvalidToken)
		}
		return c.static.Verify(ctx, raw)
	}
	if c.oauth != nil {
		return c.oauth.Verify(ctx, raw)
	}
	return nil, fmt.Errorf("malformed token: %w", ErrInvalidToken)
}
