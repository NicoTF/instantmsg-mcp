package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type testSigningKey struct {
	kid    string
	method jwt.SigningMethod
	signer any
	jwk    map[string]any
}

func rsaSigningKey(t *testing.T, kid string) testSigningKey {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return testSigningKey{
		kid: kid, method: jwt.SigningMethodRS256, signer: private,
		jwk: map[string]any{
			"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(private.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(private.E)).Bytes()),
		},
	}
}

func ecSigningKey(t *testing.T, kid string) testSigningKey {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}
	size := (private.Curve.Params().BitSize + 7) / 8
	return testSigningKey{
		kid: kid, method: jwt.SigningMethodES256, signer: private,
		jwk: map[string]any{
			"kty": "EC", "kid": kid, "use": "sig", "alg": "ES256", "crv": "P-256",
			"x": base64.RawURLEncoding.EncodeToString(padBytes(private.X.Bytes(), size)),
			"y": base64.RawURLEncoding.EncodeToString(padBytes(private.Y.Bytes(), size)),
		},
	}
}

func edSigningKey(t *testing.T, kid string) testSigningKey {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate Ed25519 key: %v", err)
	}
	return testSigningKey{
		kid: kid, method: jwt.SigningMethodEdDSA, signer: private,
		jwk: map[string]any{
			"kty": "OKP", "kid": kid, "use": "sig", "alg": "EdDSA", "crv": "Ed25519",
			"x": base64.RawURLEncoding.EncodeToString(public),
		},
	}
}

func padBytes(value []byte, size int) []byte {
	if len(value) >= size {
		return value
	}
	padded := make([]byte, size)
	copy(padded[size-len(value):], value)
	return padded
}

type jwksTestServer struct {
	server *httptest.Server
	mu     sync.Mutex
	keys   []testSigningKey
}

func newJWKSTestServer(t *testing.T, keys ...testSigningKey) *jwksTestServer {
	t.Helper()
	jwks := &jwksTestServer{keys: keys}
	jwks.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		jwks.mu.Lock()
		defer jwks.mu.Unlock()
		payload := map[string]any{"keys": make([]map[string]any, 0, len(jwks.keys))}
		for _, key := range jwks.keys {
			payload["keys"] = append(payload["keys"].([]map[string]any), key.jwk)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=60")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(jwks.server.Close)
	return jwks
}

func (j *jwksTestServer) add(key testSigningKey) {
	j.mu.Lock()
	j.keys = append(j.keys, key)
	j.mu.Unlock()
}

func signTestToken(t *testing.T, key testSigningKey, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(key.method, claims)
	token.Header["kid"] = key.kid
	signed, err := token.SignedString(key.signer)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

func baseClaims(issuer string, audience any) jwt.MapClaims {
	return jwt.MapClaims{
		"iss":   issuer,
		"aud":   audience,
		"sub":   "user-1",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"iat":   time.Now().Add(-time.Minute).Unix(),
		"scope": "messaging:read messaging:send",
	}
}

func newTestVerifier(t *testing.T, jwks *jwksTestServer, opts ...func(*OAuthConfig)) *OAuthVerifier {
	t.Helper()
	cfg := OAuthConfig{
		Issuer:     "https://auth.example.com",
		Audience:   "https://msgmcp.example.com",
		JWKSURL:    jwks.server.URL,
		Algorithms: []string{"RS256", "ES256", "EdDSA"},
		ClockSkew:  30 * time.Second,
	}
	for _, option := range opts {
		option(&cfg)
	}
	verifier, err := NewOAuthVerifier(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewOAuthVerifier: %v", err)
	}
	return verifier
}

func TestOAuthVerifierAcceptsRSA(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	verifier := newTestVerifier(t, jwks)

	info, err := verifier.Verify(context.Background(), signTestToken(t, key, baseClaims("https://auth.example.com", "https://msgmcp.example.com")))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if info.UserID != "user-1" || len(info.Scopes) != 2 || info.Expiration.IsZero() {
		t.Fatalf("token info = %+v", info)
	}
	if verifier.KeyCount() != 1 {
		t.Fatalf("key count = %d", verifier.KeyCount())
	}
}

func TestOAuthVerifierAcceptsECAndEdDSA(t *testing.T) {
	for name, factory := range map[string]func(*testing.T, string) testSigningKey{
		"EC": ecSigningKey, "Ed25519": edSigningKey,
	} {
		t.Run(name, func(t *testing.T) {
			key := factory(t, "key-1")
			jwks := newJWKSTestServer(t, key)
			verifier := newTestVerifier(t, jwks)
			if _, err := verifier.Verify(context.Background(), signTestToken(t, key, baseClaims("https://auth.example.com", "https://msgmcp.example.com"))); err != nil {
				t.Fatalf("Verify: %v", err)
			}
		})
	}
}

func TestOAuthVerifierRejects(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	verifier := newTestVerifier(t, jwks)
	now := time.Now()

	claimsWith := func(update func(jwt.MapClaims)) jwt.MapClaims {
		claims := baseClaims("https://auth.example.com", "https://msgmcp.example.com")
		update(claims)
		return claims
	}

	cases := map[string]jwt.MapClaims{
		"wrong issuer":      claimsWith(func(c jwt.MapClaims) { c["iss"] = "https://evil.example.com" }),
		"wrong audience":    claimsWith(func(c jwt.MapClaims) { c["aud"] = "https://other.example.com" }),
		"expired":           claimsWith(func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Minute).Unix() }),
		"no expiration":     claimsWith(func(c jwt.MapClaims) { delete(c, "exp") }),
		"not before future": claimsWith(func(c jwt.MapClaims) { c["nbf"] = now.Add(10 * time.Minute).Unix() }),
		"no scopes":         claimsWith(func(c jwt.MapClaims) { delete(c, "scope") }),
		"unknown scope":     claimsWith(func(c jwt.MapClaims) { c["scope"] = "unknown:scope" }),
		"no subject":        claimsWith(func(c jwt.MapClaims) { delete(c, "sub") }),
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			token := signTestToken(t, key, claims)
			if _, err := verifier.Verify(context.Background(), token); err == nil {
				t.Fatal("Verify should fail")
			} else if !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("error = %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestOAuthVerifierTrailingSlashAndAudienceArray(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	verifier := newTestVerifier(t, jwks, func(cfg *OAuthConfig) {
		cfg.Audience = "https://msgmcp.example.com/"
	})
	claims := baseClaims("https://auth.example.com/", []any{"https://other.example.com", "https://msgmcp.example.com"})
	claims["scope"] = "messaging:read"
	claims["scp"] = []string{"messaging:send"}
	info, err := verifier.Verify(context.Background(), signTestToken(t, key, claims))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(info.Scopes) != 2 {
		t.Fatalf("scopes = %v", info.Scopes)
	}
}

func TestOAuthVerifierClientIDFallback(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	verifier := newTestVerifier(t, jwks)
	claims := baseClaims("https://auth.example.com", "https://msgmcp.example.com")
	delete(claims, "sub")
	claims["client_id"] = "https://client.example.com/metadata.json"
	info, err := verifier.Verify(context.Background(), signTestToken(t, key, claims))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if info.UserID != "https://client.example.com/metadata.json" {
		t.Fatalf("user id = %q", info.UserID)
	}
}

func TestOAuthVerifierUnknownKeyAndAlgorithms(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	verifier := newTestVerifier(t, jwks)

	unknown := rsaSigningKey(t, "rsa-2")
	if _, err := verifier.Verify(context.Background(), signTestToken(t, unknown, baseClaims("https://auth.example.com", "https://msgmcp.example.com"))); err == nil {
		t.Fatal("unknown kid should be rejected")
	}

	noneToken, err := jwt.NewWithClaims(jwt.SigningMethodNone, baseClaims("https://auth.example.com", "https://msgmcp.example.com")).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("sign none token: %v", err)
	}
	if _, err := verifier.Verify(context.Background(), noneToken); err == nil {
		t.Fatal("alg none should be rejected")
	}

	hmac := jwt.NewWithClaims(jwt.SigningMethodHS256, baseClaims("https://auth.example.com", "https://msgmcp.example.com"))
	hmac.Header["kid"] = "rsa-1"
	hmacToken, err := hmac.SignedString([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("sign HMAC token: %v", err)
	}
	if _, err := verifier.Verify(context.Background(), hmacToken); err == nil {
		t.Fatal("HS256 should be rejected")
	}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

func TestOAuthVerifierRefreshesUnknownKey(t *testing.T) {
	first := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, first)
	clock := &testClock{now: time.Now()}
	verifier := newTestVerifier(t, jwks, func(cfg *OAuthConfig) { cfg.Now = clock.Now })

	second := rsaSigningKey(t, "rsa-2")
	jwks.add(second)
	clock.Advance(11 * time.Second)
	if _, err := verifier.Verify(context.Background(), signTestToken(t, second, baseClaims("https://auth.example.com", "https://msgmcp.example.com"))); err != nil {
		t.Fatalf("Verify after refresh: %v", err)
	}
	if verifier.KeyCount() != 2 {
		t.Fatalf("key count = %d, want 2", verifier.KeyCount())
	}
}

func TestDiscoverAuthorizationServer(t *testing.T) {
	key := rsaSigningKey(t, "rsa-1")
	jwks := newJWKSTestServer(t, key)
	var issuer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                issuer + "/auth",
			"token_endpoint":                        issuer + "/token",
			"jwks_uri":                              jwks.server.URL,
			"code_challenge_methods_supported":      []string{"S256"},
			"client_id_metadata_document_supported": true,
		})
	}))
	defer server.Close()
	issuer = server.URL

	meta, err := DiscoverAuthorizationServer(context.Background(), issuer, server.Client())
	if err != nil {
		t.Fatalf("DiscoverAuthorizationServer: %v", err)
	}
	if meta.JWKSURI != jwks.server.URL || !meta.ClientIDMetadataDocumentSupported {
		t.Fatalf("metadata = %+v", meta)
	}

	verifier, err := NewOAuthVerifier(context.Background(), OAuthConfig{
		Issuer:     issuer,
		Audience:   "https://msgmcp.example.com",
		Algorithms: []string{"RS256"},
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewOAuthVerifier with discovery: %v", err)
	}
	if verifier.KeyCount() != 1 {
		t.Fatalf("key count = %d", verifier.KeyCount())
	}
}

func TestDiscoverAuthorizationServerPathIssuer(t *testing.T) {
	var issuer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server/realms/msgmcp" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                           issuer,
			"authorization_endpoint":           issuer + "/auth",
			"token_endpoint":                   issuer + "/token",
			"jwks_uri":                         issuer + "/jwks",
			"code_challenge_methods_supported": []string{"S256"},
		})
	}))
	defer server.Close()
	issuer = server.URL + "/realms/msgmcp"

	meta, err := DiscoverAuthorizationServer(context.Background(), issuer, server.Client())
	if err != nil {
		t.Fatalf("DiscoverAuthorizationServer: %v", err)
	}
	if meta.Issuer != issuer {
		t.Fatalf("issuer = %q", meta.Issuer)
	}
}

func TestChainRoutesByPrefix(t *testing.T) {
	static := &stubVerifier{info: &TokenInfo{UserID: "static"}}
	oauth := &stubVerifier{info: &TokenInfo{UserID: "oauth"}}
	chain := NewChain(static, oauth)

	info, err := chain.Verify(context.Background(), tokenPrefix+"abc")
	if err != nil || info.UserID != "static" {
		t.Fatalf("static verify = %+v, %v", info, err)
	}
	info, err = chain.Verify(context.Background(), "eyJhbGciOiJSUzI1NiJ9.payload.signature")
	if err != nil || info.UserID != "oauth" {
		t.Fatalf("oauth verify = %+v, %v", info, err)
	}

	oauthOnly := NewChain(nil, oauth)
	if _, err := oauthOnly.Verify(context.Background(), tokenPrefix+"abc"); err == nil {
		t.Fatal("static token should be rejected when static tokens are disabled")
	}
	staticOnly := NewChain(static, nil)
	if _, err := staticOnly.Verify(context.Background(), "not-a-static-token"); err == nil {
		t.Fatal("non-static token should be rejected when OAuth is disabled")
	}
}

type stubVerifier struct {
	info *TokenInfo
	err  error
}

func (s *stubVerifier) Verify(context.Context, string) (*TokenInfo, error) {
	return s.info, s.err
}
