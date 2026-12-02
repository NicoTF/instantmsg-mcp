package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/audit"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/media"
	"github.com/NicoTF/instantmsg-mcp/internal/policy"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

const testToken = "test-token" //nolint:gosec // test fixture

type staticVerifier struct {
	token string
	info  *auth.TokenInfo
	err   error
}

func (v staticVerifier) Verify(_ context.Context, raw string) (*auth.TokenInfo, error) {
	if v.err != nil {
		return nil, v.err
	}
	if raw != v.token || v.info == nil {
		return nil, fmt.Errorf("%w", auth.ErrInvalidToken)
	}
	return v.info, nil
}

func mediaReadVerifier() staticVerifier {
	return staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     []string{auth.ScopeRead, auth.ScopeMedia},
			Expiration: time.Now().Add(time.Hour),
			UserID:     "test-token-id",
		},
	}
}

func readVerifier() staticVerifier {
	return staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     []string{auth.ScopeRead},
			Expiration: time.Now().Add(time.Hour),
			UserID:     "test-token-id",
		},
	}
}

func newGatewayHarness(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, verifier auth.Verifier) *httptest.Server {
	t.Helper()
	return newGatewayHTTP(t, connectorServer, verifier, false)
}

func newTLSHarness(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, verifier auth.Verifier) *httptest.Server {
	t.Helper()
	return newGatewayHTTP(t, connectorServer, verifier, true)
}

// harnessOptions overrides the default gateway test dependencies.
type harnessOptions struct {
	verifier        auth.Verifier
	policy          PolicySource
	limits          policy.Limiter
	audit           audit.Recorder
	confirmations   *Confirmation
	now             func() time.Time
	oauth           *OAuthMetadata
	useTLS          bool
	accountID       string
	messages        MessageStore
	mediaCache      *media.Cache
	mediaConfig     MediaConfig
	maxRequestBytes int64
}

// allowSendPolicy is the permissive policy used by the pre-M5 gateway tests. It
// is intentionally explicit: production defaults deny sends.
func allowSendPolicy() *policy.Snapshot {
	snapshot, err := policy.Parse([]byte("defaults:\n  read: allow\n  send: allow\n"))
	if err != nil {
		panic(err)
	}
	return snapshot
}

func newGatewayHTTP(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, verifier auth.Verifier, useTLS bool) *httptest.Server {
	t.Helper()
	return newGatewayWithOptions(t, connectorServer, harnessOptions{verifier: verifier, useTLS: useTLS})
}

func newGatewayWithOptions(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, opts harnessOptions) *httptest.Server {
	t.Helper()
	_, httpServer := newGatewayServerWithOptions(t, connectorServer, opts)
	return httpServer
}

// newGatewayServerWithOptions also returns the gateway server so tests can
// drive the notifier directly.
func newGatewayServerWithOptions(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, opts harnessOptions) (*Server, *httptest.Server) {
	t.Helper()
	if connectorServer == nil {
		connectorServer = fake.New()
	}
	if opts.verifier == nil {
		opts.verifier = readVerifier()
	}
	if opts.policy == nil {
		opts.policy = policy.NewStatic(allowSendPolicy())
	}

	accountID := opts.accountID
	if accountID == "" {
		accountID = fake.AccountID
	}
	connection, stop, err := connectorsdk.DialInProcess(context.Background(), connectorServer)
	if err != nil {
		t.Fatalf("DialInProcess: %v", err)
	}
	t.Cleanup(stop)

	registry, err := connector.NewRegistry(connector.Entry{
		AccountID: accountID,
		Client:    connectorsdk.NewClient(connection),
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := New(Config{
		Listen:              "127.0.0.1:0",
		PublicURL:           "http://127.0.0.1:8080",
		ShutdownTimeout:     time.Second,
		OAuth:               opts.oauth,
		MaxRequestBodyBytes: opts.maxRequestBytes,
	}, logger, Dependencies{
		Pinger:        fakePinger{},
		Connectors:    registry,
		Tokens:        opts.verifier,
		Policy:        opts.policy,
		Limits:        opts.limits,
		Audit:         opts.audit,
		Confirmations: opts.confirmations,
		Messages:      opts.messages,
		Media:         opts.mediaCache,
		MediaConfig:   opts.mediaConfig,
		Now:           opts.now,
	})
	t.Cleanup(server.Close)
	var httpServer *httptest.Server
	if opts.useTLS {
		httpServer = httptest.NewTLSServer(server.Handler())
	} else {
		httpServer = httptest.NewServer(server.Handler())
	}
	t.Cleanup(httpServer.Close)
	return server, httpServer
}

func newAuthedHarness(t *testing.T, connectorServer connectorv1.ConnectorServiceServer) (*httptest.Server, string) {
	t.Helper()
	return newGatewayHarness(t, connectorServer, readVerifier()), testToken
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

func connectMCP(t *testing.T, endpoint, token string, base *http.Client) *mcp.ClientSession {
	t.Helper()
	if base == nil {
		base = &http.Client{Timeout: 30 * time.Second}
	}
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "msgmcp-test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: bearerTransport{base: transport, token: token}, Timeout: 30 * time.Second},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func newAuthedSession(t *testing.T, connectorServer connectorv1.ConnectorServiceServer) *mcp.ClientSession {
	t.Helper()
	server, token := newAuthedHarness(t, connectorServer)
	return connectMCP(t, server.URL+"/mcp", token, nil)
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return result
}

func decodeStructured[T any](t *testing.T, result *mcp.CallToolResult) T {
	t.Helper()
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var output T
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatalf("decode structured content %s: %v", encoded, err)
	}
	return output
}

func resultText(result *mcp.CallToolResult) string {
	if len(result.Content) == 0 {
		return ""
	}
	text, _ := result.Content[0].(*mcp.TextContent)
	if text == nil {
		return ""
	}
	return text.Text
}
