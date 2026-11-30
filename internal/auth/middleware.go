package auth

import (
	"context"
	"fmt"
	"net/http"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TokenInfo is the SDK's bearer-token information.
type TokenInfo = mcpauth.TokenInfo

// Verifier authenticates a raw bearer token. Store implements it; tests use a
// small in-memory implementation.
type Verifier interface {
	Verify(ctx context.Context, rawToken string) (*TokenInfo, error)
}

// HTTPMiddleware authenticates bearer tokens and requires every scope in
// requiredScopes. Successful requests carry the token in the context so the
// MCP SDK exposes it to tool handlers as RequestExtra.TokenInfo.
func HTTPMiddleware(verifier Verifier, requiredScopes ...string) func(http.Handler) http.Handler {
	if verifier == nil {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "authentication not configured", http.StatusServiceUnavailable)
			})
		}
	}
	sdkVerifier := func(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		return verifier.Verify(ctx, token)
	}
	return mcpauth.RequireBearerToken(sdkVerifier, &mcpauth.RequireBearerTokenOptions{Scopes: requiredScopes})
}

// Scopes returns the scopes of the authenticated request, preferring the
// SDK-provided RequestExtra and falling back to the handler context.
func Scopes(ctx context.Context, req *mcp.CallToolRequest) []string {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		return req.Extra.TokenInfo.Scopes
	}
	if info := mcpauth.TokenInfoFromContext(ctx); info != nil {
		return info.Scopes
	}
	return nil
}

// CheckScope returns ErrMissingScope when the request token lacks scope.
func CheckScope(ctx context.Context, req *mcp.CallToolRequest, scope string) error {
	if HasScope(Scopes(ctx, req), scope) {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrMissingScope, scope)
}
