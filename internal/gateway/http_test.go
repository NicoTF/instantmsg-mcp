package gateway

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
)

const discoverBody = `{"jsonrpc":"2.0","id":1,"method":"server/discover",` +
	`"params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
	`"io.modelcontextprotocol/clientInfo":{"name":"msgmcp-test","version":"1.0.0"},` +
	`"io.modelcontextprotocol/clientCapabilities":{}}}}`

type discoverResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func postDiscover(t *testing.T, serverURL, token string) discoverResponse {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, serverURL+"/mcp", strings.NewReader(discoverBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Method", "server/discover")
	request.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 8192))
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return discoverResponse{StatusCode: response.StatusCode, Header: response.Header.Clone(), Body: body}
}

func TestAuthMissingToken(t *testing.T) {
	server := newGatewayHarness(t, nil, readVerifier())
	response := postDiscover(t, server.URL, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
	if challenge := response.Header.Get("WWW-Authenticate"); challenge != "" && !strings.Contains(challenge, "Bearer") {
		t.Fatalf("WWW-Authenticate = %q", challenge)
	}
}

func TestAuthInvalidToken(t *testing.T) {
	server := newGatewayHarness(t, nil, readVerifier())
	if response := postDiscover(t, server.URL, "wrong"); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
}

func TestAuthSendOnlyTokenCannotRead(t *testing.T) {
	verifier := staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     []string{auth.ScopeSend},
			Expiration: time.Now().Add(time.Hour),
		},
	}
	server := newGatewayHarness(t, nil, verifier)
	if response := postDiscover(t, server.URL, testToken); response.StatusCode != http.StatusOK {
		t.Fatalf("discover status = %d, want 200", response.StatusCode)
	}
	session := connectMCP(t, server.URL+"/mcp", testToken, nil)
	assertToolError(t, callTool(t, session, "list_accounts", nil), codePermissionDenied)
}

func TestAuthExpiredToken(t *testing.T) {
	verifier := staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     []string{auth.ScopeRead},
			Expiration: time.Now().Add(-time.Hour),
		},
	}
	server := newGatewayHarness(t, nil, verifier)
	if response := postDiscover(t, server.URL, testToken); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}
}

func TestStatelessNoSessionHeader(t *testing.T) {
	server := newGatewayHarness(t, nil, readVerifier())
	for i := range 2 {
		response := postDiscover(t, server.URL, testToken)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("request %d status = %d: %s", i, response.StatusCode, response.Body)
		}
		if sessionID := response.Header.Get("Mcp-Session-Id"); sessionID != "" {
			t.Fatalf("stateless response %d set Mcp-Session-Id %q", i, sessionID)
		}
		if !strings.Contains(string(response.Body), "supportedVersions") {
			t.Fatalf("discover response %d = %s", i, response.Body)
		}
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/mcp", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Accept", "text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /mcp: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status = %d, want 405", response.StatusCode)
	}
	if allow := response.Header.Get("Allow"); allow != http.MethodPost {
		t.Fatalf("Allow = %q, want POST", allow)
	}
}

func TestMCPOverTLS(t *testing.T) {
	server := newTLSHarness(t, nil, readVerifier())
	session := connectMCP(t, server.URL+"/mcp", testToken, server.Client())
	result := callTool(t, session, "list_accounts", nil)
	if result.IsError {
		t.Fatalf("list_accounts over TLS failed: %s", resultText(result))
	}
	output := decodeStructured[listAccountsOutput](t, result)
	if len(output.Accounts) != 1 || output.Accounts[0].AccountID != "wa:demo" {
		t.Fatalf("accounts = %+v", output.Accounts)
	}
}
