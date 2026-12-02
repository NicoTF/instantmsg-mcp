package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	jwksDefaultTTL     = 5 * time.Minute
	jwksMinTTL         = time.Minute
	jwksMaxTTL         = time.Hour
	jwksUnknownRefresh = 10 * time.Second
	jwksMaxBodyBytes   = 1 << 20
)

// jwksUnavailableError distinguishes a transport/JWKS failure (500) from an
// invalid token (401).
type jwksUnavailableError struct{ err error }

func (e *jwksUnavailableError) Error() string { return "oauth: jwks unavailable: " + e.err.Error() }
func (e *jwksUnavailableError) Unwrap() error { return e.err }

type jwkSet struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// jwksCache fetches and caches a JSON Web Key Set. It refreshes on expiry and,
// with a throttle, when a token references an unknown key id.
type jwksCache struct {
	client *http.Client
	url    string
	now    func() time.Time

	mu          sync.Mutex
	byKid       map[string][]any
	all         []any
	fetched     time.Time
	lastAttempt time.Time
	ttl         time.Duration
}

func newJWKSCache(client *http.Client, url string, now func() time.Time) *jwksCache {
	return &jwksCache{
		client:      client,
		url:         url,
		now:         now,
		byKid:       make(map[string][]any),
		ttl:         jwksDefaultTTL,
		lastAttempt: time.Time{},
	}
}

// refresh fetches the key set and replaces the cache. It always records the
// attempt time, even on failure, to bound refresh storms.
func (c *jwksCache) refresh(ctx context.Context) error {
	c.mu.Lock()
	c.lastAttempt = c.now()
	c.mu.Unlock()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return &jwksUnavailableError{err: err}
	}
	request.Header.Set("Accept", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		return &jwksUnavailableError{err: err}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return &jwksUnavailableError{err: fmt.Errorf("jwks endpoint returned %s", response.Status)}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, jwksMaxBodyBytes))
	if err != nil {
		return &jwksUnavailableError{err: err}
	}
	var set jwkSet
	if err := json.Unmarshal(body, &set); err != nil {
		return &jwksUnavailableError{err: fmt.Errorf("decode jwks: %w", err)}
	}

	byKid := make(map[string][]any, len(set.Keys))
	all := make([]any, 0, len(set.Keys))
	for _, key := range set.Keys {
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		publicKey, ok := parseJWK(key)
		if !ok {
			continue
		}
		all = append(all, publicKey)
		byKid[key.Kid] = append(byKid[key.Kid], publicKey)
	}
	if len(all) == 0 {
		return &jwksUnavailableError{err: errors.New("jwks contains no usable signing keys")}
	}

	c.mu.Lock()
	c.byKid = byKid
	c.all = all
	c.fetched = c.now()
	c.ttl = cacheTTL(response.Header.Get("Cache-Control"))
	c.mu.Unlock()
	return nil
}

// key returns a public key for kid. An empty kid is only accepted when a single
// key is published.
func (c *jwksCache) key(ctx context.Context, kid string) (any, error) {
	if err := c.ensureFresh(ctx, kid); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if kid != "" {
		if keys := c.byKid[kid]; len(keys) > 0 {
			return keys[0], nil
		}
		return nil, fmt.Errorf("oauth: unknown signing key %q: %w", kid, ErrInvalidToken)
	}
	if len(c.all) == 1 {
		return c.all[0], nil
	}
	return nil, fmt.Errorf("oauth: token has no key id and jwks has %d keys: %w", len(c.all), ErrInvalidToken)
}

func (c *jwksCache) ensureFresh(ctx context.Context, kid string) error {
	c.mu.Lock()
	expired := c.now().Sub(c.fetched) > c.ttl
	known := kid == "" && len(c.all) == 1
	if kid != "" && len(c.byKid[kid]) > 0 {
		known = true
	}
	retry := kid != "" && !known && c.now().Sub(c.lastAttempt) >= jwksUnknownRefresh
	c.mu.Unlock()

	if expired || retry {
		return c.refresh(ctx)
	}
	if !known && kid != "" {
		return fmt.Errorf("oauth: unknown signing key %q: %w", kid, ErrInvalidToken)
	}
	if !known && kid == "" {
		c.mu.Lock()
		count := len(c.all)
		c.mu.Unlock()
		return fmt.Errorf("oauth: token has no key id and jwks has %d keys: %w", count, ErrInvalidToken)
	}
	return nil
}

func (c *jwksCache) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.all)
}

func cacheTTL(header string) time.Duration {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		name, value, ok := strings.Cut(part, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "max-age") {
			continue
		}
		seconds, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || seconds <= 0 {
			continue
		}
		ttl := time.Duration(seconds) * time.Second
		if ttl < jwksMinTTL {
			return jwksMinTTL
		}
		if ttl > jwksMaxTTL {
			return jwksMaxTTL
		}
		return ttl
	}
	return jwksDefaultTTL
}

func parseJWK(key jwk) (any, bool) {
	switch key.Kty {
	case "RSA":
		modulus, err := decodeJWKBase64(key.N)
		if err != nil {
			return nil, false
		}
		exponentBytes, err := decodeJWKBase64(key.E)
		if err != nil {
			return nil, false
		}
		exponent := new(big.Int).SetBytes(exponentBytes).Int64()
		if exponent < 3 || exponent > 1<<31-1 {
			return nil, false
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: int(exponent)}, true
	case "EC":
		var curve elliptic.Curve
		switch key.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, false
		}
		xBytes, err := decodeJWKBase64(key.X)
		if err != nil {
			return nil, false
		}
		yBytes, err := decodeJWKBase64(key.Y)
		if err != nil {
			return nil, false
		}
		size := (curve.Params().BitSize + 7) / 8
		uncompressed := make([]byte, 1+2*size)
		uncompressed[0] = 4 // uncompressed point
		copy(uncompressed[1:1+size], padCoordinate(xBytes, size))
		copy(uncompressed[1+size:], padCoordinate(yBytes, size))
		publicKey, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
		if err != nil {
			return nil, false
		}
		return publicKey, true
	case "OKP":
		if key.Crv != "Ed25519" {
			return nil, false
		}
		publicKey, err := decodeJWKBase64(key.X)
		if err != nil || len(publicKey) != ed25519.PublicKeySize {
			return nil, false
		}
		return ed25519.PublicKey(publicKey), true
	default:
		return nil, false
	}
}

// padCoordinate left-pads an EC coordinate to the curve size.
func padCoordinate(value []byte, size int) []byte {
	if len(value) >= size {
		return value
	}
	padded := make([]byte, size)
	copy(padded[size-len(value):], value)
	return padded
}

func decodeJWKBase64(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("empty jwk value")
	}
	if decoded, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return decoded, nil
	}
	return base64.URLEncoding.DecodeString(value)
}
