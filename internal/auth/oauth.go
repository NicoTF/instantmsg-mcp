package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// maxOAuthTokenLength bounds JWT parsing work. Static tokens are much shorter
// (maxTokenLength); signed JWTs routinely exceed it.
const maxOAuthTokenLength = 8192

// SupportedAlgorithms lists the asymmetric JWS algorithms accepted from OAuth
// access tokens. HMAC and "none" are deliberately excluded: an access token is
// signed by an external authorization server, never by a shared secret.
var SupportedAlgorithms = []string{
	"RS256", "RS384", "RS512",
	"PS256", "PS384", "PS512",
	"ES256", "ES384", "ES512",
	"EdDSA",
}

// OAuthConfig configures the OAuth 2.1 resource-server token verifier.
type OAuthConfig struct {
	// Issuer is the exact issuer identifier of the authorization server.
	Issuer string
	// Audience is the RFC 8707 resource indicator this gateway serves.
	Audience string
	// JWKSURL overrides authorization-server discovery when set.
	JWKSURL string
	// Algorithms restricts the accepted JWS algorithms.
	Algorithms []string
	// ClockSkew tolerates small clock differences between issuer and gateway.
	ClockSkew time.Duration
	// HTTPClient fetches JWKS documents. A default client is used when nil.
	HTTPClient *http.Client
	// Now is injectable for tests.
	Now func() time.Time
}

// OAuthVerifier validates signed JWT access tokens against the configured
// issuer, audience and JWKS.
type OAuthVerifier struct {
	issuer     string
	audience   string
	algorithms []string
	leeway     time.Duration
	now        func() time.Time
	jwks       *jwksCache
}

// NewOAuthVerifier builds a verifier and prefetches the signing keys, so a
// misconfigured issuer or unreachable JWKS fails at startup instead of on the
// first request.
func NewOAuthVerifier(ctx context.Context, cfg OAuthConfig) (*OAuthVerifier, error) {
	issuer := strings.TrimRight(strings.TrimSpace(cfg.Issuer), "/")
	audience := strings.TrimRight(strings.TrimSpace(cfg.Audience), "/")
	if issuer == "" {
		return nil, errors.New("oauth: issuer is required")
	}
	if audience == "" {
		return nil, errors.New("oauth: audience is required")
	}
	algorithms := cfg.Algorithms
	if len(algorithms) == 0 {
		algorithms = slices.Clone(SupportedAlgorithms)
	}
	for _, algorithm := range algorithms {
		if !slices.Contains(SupportedAlgorithms, algorithm) {
			return nil, fmt.Errorf("oauth: unsupported signing algorithm %q", algorithm)
		}
	}
	if cfg.ClockSkew < 0 || cfg.ClockSkew > 5*time.Minute {
		return nil, errors.New("oauth: clock skew must be between 0 and 5m")
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	jwksURL := strings.TrimSpace(cfg.JWKSURL)
	if jwksURL == "" {
		meta, err := DiscoverAuthorizationServer(ctx, issuer, client)
		if err != nil {
			return nil, err
		}
		jwksURL = meta.JWKSURI
	}
	if jwksURL == "" {
		return nil, errors.New("oauth: authorization server metadata has no jwks_uri")
	}

	cache := newJWKSCache(client, jwksURL, now)
	if err := cache.refresh(ctx); err != nil {
		return nil, fmt.Errorf("oauth: load jwks: %w", err)
	}

	return &OAuthVerifier{
		issuer:     issuer,
		audience:   audience,
		algorithms: algorithms,
		leeway:     cfg.ClockSkew,
		now:        now,
		jwks:       cache,
	}, nil
}

// KeyCount reports how many signing keys are cached. It is used by the
// "oauth check" command.
func (v *OAuthVerifier) KeyCount() int {
	if v == nil || v.jwks == nil {
		return 0
	}
	return v.jwks.count()
}

// Verify implements Verifier. Token failures wrap ErrInvalidToken; JWKS
// transport failures are returned as plain errors so the middleware answers
// 500 instead of disguising an outage as a bad token.
func (v *OAuthVerifier) Verify(ctx context.Context, raw string) (*mcpauth.TokenInfo, error) {
	if v == nil || v.jwks == nil {
		return nil, errors.New("oauth: verifier is not configured")
	}
	if len(raw) == 0 || len(raw) > maxOAuthTokenLength {
		return nil, fmt.Errorf("oauth: malformed token: %w", ErrInvalidToken)
	}

	claims := &oauthClaims{}
	parser := jwt.NewParser(
		jwt.WithValidMethods(v.algorithms),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(v.leeway),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(v.now),
	)
	token, err := parser.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return v.jwks.key(ctx, kid)
	})
	if err != nil {
		var unavailable *jwksUnavailableError
		if errors.As(err, &unavailable) {
			return nil, err
		}
		return nil, fmt.Errorf("oauth: invalid token: %w", ErrInvalidToken)
	}
	if !token.Valid {
		return nil, fmt.Errorf("oauth: invalid token: %w", ErrInvalidToken)
	}

	if !issuersEqual(claims.Issuer, v.issuer) {
		return nil, fmt.Errorf("oauth: token issuer mismatch: %w", ErrInvalidToken)
	}
	if !oauthex.MatchesResource([]string(claims.Audience), v.audience) {
		return nil, fmt.Errorf("oauth: token audience mismatch: %w", ErrInvalidToken)
	}

	scopes := claims.supportedScopes()
	if len(scopes) == 0 {
		return nil, fmt.Errorf("oauth: token carries no supported scope: %w", ErrInvalidToken)
	}
	if claims.ExpiresAt == nil {
		return nil, fmt.Errorf("oauth: token has no expiration: %w", ErrInvalidToken)
	}

	userID := strings.TrimSpace(claims.Subject)
	if userID == "" {
		userID = strings.TrimSpace(claims.ClientID)
	}
	if userID == "" {
		return nil, fmt.Errorf("oauth: token has neither sub nor client_id: %w", ErrInvalidToken)
	}

	extra := map[string]any{"issuer": claims.Issuer}
	if claims.ClientID != "" {
		extra["client_id"] = claims.ClientID
	}
	return &mcpauth.TokenInfo{
		Scopes:     scopes,
		Expiration: claims.ExpiresAt.Time,
		UserID:     userID,
		Extra:      extra,
	}, nil
}

// issuersEqual compares issuer identifiers tolerating a single trailing slash,
// which authorization servers emit inconsistently.
func issuersEqual(got, want string) bool {
	return strings.TrimRight(strings.TrimSpace(got), "/") == strings.TrimRight(strings.TrimSpace(want), "/")
}

type oauthClaims struct {
	jwt.RegisteredClaims
	Scope    string    `json:"scope"`
	Scopes   scopeList `json:"scp"`
	ClientID string    `json:"client_id"`
}

func (c *oauthClaims) supportedScopes() []string {
	seen := make(map[string]struct{})
	scopes := make([]string, 0, len(KnownScopes))
	add := func(raw string) {
		for _, scope := range strings.Fields(raw) {
			if _, exists := seen[scope]; exists {
				continue
			}
			if slices.Contains(KnownScopes, scope) {
				seen[scope] = struct{}{}
				scopes = append(scopes, scope)
			}
		}
	}
	add(c.Scope)
	for _, scope := range c.Scopes {
		add(scope)
	}
	return scopes
}

// scopeList accepts both the array form used by some identity providers and a
// space-separated string.
type scopeList []string

// UnmarshalJSON decodes either a JSON string or an array of strings.
func (s *scopeList) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = strings.Fields(single)
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*s = many
	return nil
}
