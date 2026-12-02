package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newOAuthServer(t *testing.T, cimd bool) *httptest.Server {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	var issuer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                issuer,
				"authorization_endpoint":                issuer + "/auth",
				"token_endpoint":                        issuer + "/token",
				"jwks_uri":                              issuer + "/jwks",
				"code_challenge_methods_supported":      []string{"S256"},
				"client_id_metadata_document_supported": cimd,
			})
		case "/jwks":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
				"kty": "RSA", "kid": "rsa-1", "use": "sig", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(private.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(private.E)).Bytes()),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	issuer = server.URL
	return server
}

func TestOAuthCheck(t *testing.T) {
	server := newOAuthServer(t, true)
	var stdout, stderr bytes.Buffer
	code := runOAuth(context.Background(), []string{"check", "--issuer", server.URL}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}
	output := stdout.String()
	for _, want := range []string{"cimd: true", "jwks_keys: 1", "issuer: " + server.URL} {
		if !strings.Contains(output, want) {
			t.Errorf("output missing %q:\n%s", want, output)
		}
	}
}

func TestOAuthCheckRequiresCIMD(t *testing.T) {
	server := newOAuthServer(t, false)
	var stdout, stderr bytes.Buffer
	if code := runOAuth(context.Background(), []string{"check", "--issuer", server.URL}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "client_id_metadata_document_supported") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := runOAuth(context.Background(), []string{"check", "--issuer", server.URL, "--skip-cimd-check"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code with skip = %d, stderr = %s", code, stderr.String())
	}
}

func TestOAuthCheckUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runOAuth(context.Background(), []string{"check"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if code := runOAuth(context.Background(), []string{"bogus"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}
