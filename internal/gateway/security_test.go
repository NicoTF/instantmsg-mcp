package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/audit"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/policy"
)

const demoAlice = "wa:demo:alice@s.whatsapp.net"

func mustPolicy(t *testing.T, document string) *policy.Manager {
	t.Helper()
	snapshot, err := policy.Parse([]byte(document))
	if err != nil {
		t.Fatalf("parse policy: %v", err)
	}
	return policy.NewStatic(snapshot)
}

type recordingAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	err     error
}

func (r *recordingAudit) Append(_ context.Context, entry audit.Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.entries = append(r.entries, entry)
	return nil
}

func (r *recordingAudit) snapshot() []audit.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]audit.Entry(nil), r.entries...)
}

type failingAudit struct{}

func (failingAudit) Append(context.Context, audit.Entry) error {
	return errors.New("audit unavailable")
}

type fakeLimiter struct {
	mu    sync.Mutex
	err   error
	calls int
}

func (l *fakeLimiter) Reserve(context.Context, policy.Limits, string, string, string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return l.err
}

// countingConnector counts Send calls while delegating to the fake connector.
type countingConnector struct {
	connectorv1.ConnectorServiceServer
	mu    sync.Mutex
	sends int
}

func (c *countingConnector) Send(ctx context.Context, req *connectorv1.SendRequest) (*connectorv1.SendResponse, error) {
	c.mu.Lock()
	c.sends++
	c.mu.Unlock()
	return c.ConnectorServiceServer.Send(ctx, req)
}

func (c *countingConnector) sendCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sends
}

// telegramConnector resolves channel ids through GetChat.
type telegramConnector struct {
	connectorv1.UnimplementedConnectorServiceServer
	kind connectorv1.ChatKind
}

func (c *telegramConnector) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return &connectorv1.DescribeResponse{Account: &connectorv1.AccountInfo{
		AccountId: "tg:personal",
		Connector: "telegram",
		Status:    connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
	}}, nil
}

func (c *telegramConnector) GetChat(_ context.Context, req *connectorv1.GetChatRequest) (*connectorv1.GetChatResponse, error) {
	return &connectorv1.GetChatResponse{Details: &connectorv1.ChatDetails{Chat: &connectorv1.Chat{
		Id:        req.GetChatId(),
		AccountId: "tg:personal",
		Kind:      c.kind,
	}}}, nil
}

func (c *telegramConnector) Send(context.Context, *connectorv1.SendRequest) (*connectorv1.SendResponse, error) {
	return &connectorv1.SendResponse{Result: &connectorv1.SendResult{
		MessageId: "tg:personal:channel:42#1",
		Timestamp: timestamppb.Now(),
	}}, nil
}

func newSecuritySession(t *testing.T, connectorServer connectorv1.ConnectorServiceServer, opts harnessOptions, policyDocument string, scopes ...string) *mcp.ClientSession {
	t.Helper()
	opts.verifier = staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     scopes,
			Expiration: time.Now().Add(time.Hour),
			UserID:     "test-token-id",
		},
	}
	if opts.policy == nil {
		opts.policy = mustPolicy(t, policyDocument)
	}
	server := newGatewayWithOptions(t, connectorServer, opts)
	return connectMCP(t, server.URL+"/mcp", testToken, nil)
}

func connectMCPWithElicitation(t *testing.T, endpoint string, handler func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error), headers map[string]string) *mcp.ClientSession {
	t.Helper()
	transport := http.DefaultTransport
	client := mcp.NewClient(&mcp.Implementation{Name: "msgmcp-security-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ElicitationHandler: handler,
	})
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: endpoint,
		HTTPClient: &http.Client{Transport: bearerTransport{
			base:  headerTransport{base: transport, headers: headers},
			token: testToken,
		}, Timeout: 30 * time.Second},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for name, value := range t.headers {
		clone.Header.Set(name, value)
	}
	return t.base.RoundTrip(clone)
}

func sendScopeVerifier() staticVerifier {
	return staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     []string{auth.ScopeRead, auth.ScopeSend},
			Expiration: time.Now().Add(time.Hour),
			UserID:     "test-token-id",
		},
	}
}

func TestDefaultPolicyDeniesSend(t *testing.T) {
	auditor := &recordingAudit{}
	session := newSecuritySession(t, nil, harnessOptions{audit: auditor, policy: policy.NewStatic(policy.Default())}, "", auth.ScopeRead, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolError(t, result, codePolicyDenied)
	entries := auditor.snapshot()
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].ErrorCode != policy.ReasonDefaultDeny {
		t.Fatalf("audit entries = %+v", entries)
	}
}

func TestPolicyAllowRuleSendsAndAudits(t *testing.T) {
	auditor := &recordingAudit{}
	document := "rules:\n  - match: { chat: \"" + demoAlice + "\" }\n    send: allow\n"
	session := newSecuritySession(t, nil, harnessOptions{audit: auditor}, document, auth.ScopeRead, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "confidential body"})
	if result.IsError {
		t.Fatalf("send failed: %s", resultText(result))
	}
	entries := auditor.snapshot()
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeAllowed {
		t.Fatalf("audit entries = %+v", entries)
	}
	if strings.Contains(string(entries[0].ArgsPreview), "confidential body") {
		t.Fatalf("audit preview leaked the message text: %s", entries[0].ArgsPreview)
	}
	if entries[0].Tool != "send_message" || entries[0].TokenID != "test-token-id" {
		t.Fatalf("audit entry = %+v", entries[0])
	}
}

func TestPolicyRuleDeny(t *testing.T) {
	document := "rules:\n  - match: { chat: \"" + demoAlice + "\" }\n    send: deny\n"
	session := newSecuritySession(t, nil, harnessOptions{}, document, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonRuleDeny)
}

func TestPolicyReadDenied(t *testing.T) {
	session := newSecuritySession(t, nil, harnessOptions{}, "defaults:\n  read: deny\n", auth.ScopeRead)
	result := callTool(t, session, "list_accounts", nil)
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonReadDenied)
}

func TestPolicyReadOnlyBlocksWrites(t *testing.T) {
	connectorServer := &countingConnector{ConnectorServiceServer: fake.New()}
	session := newSecuritySession(t, connectorServer, harnessOptions{}, "read_only: true\n", auth.ScopeRead, auth.ScopeSend)

	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonReadOnly)
	if connectorServer.sendCount() != 0 {
		t.Fatal("read-only gateway sent a message")
	}
	result = callTool(t, session, "mark_read", map[string]any{"chat_id": demoAlice})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonReadOnly)

	if result := callTool(t, session, "list_accounts", nil); result.IsError {
		t.Fatalf("reads should still work in read-only mode: %s", resultText(result))
	}
}

func TestPolicyQuietHours(t *testing.T) {
	fixed := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	document := "defaults:\n  send: allow\nquiet_hours: \"00:00-23:59 UTC\"\n"
	session := newSecuritySession(t, nil, harnessOptions{now: func() time.Time { return fixed }}, document, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonQuietHours)
}

func TestPolicyLimiterMapping(t *testing.T) {
	cases := []struct {
		err        error
		wantCode   string
		wantReason string
	}{
		{&policy.LimitError{Reason: policy.ReasonChatLimit, RetryAfter: 5 * time.Second}, codeRateLimited, policy.ReasonChatLimit},
		{&policy.LimitError{Reason: policy.ReasonGlobalLimit, RetryAfter: 5 * time.Second}, codeRateLimited, policy.ReasonGlobalLimit},
		{&policy.LimitError{Reason: policy.ReasonNewRecipient}, codePolicyDenied, policy.ReasonNewRecipient},
	}
	for _, tc := range cases {
		limiter := &fakeLimiter{err: tc.err}
		session := newSecuritySession(t, nil, harnessOptions{limits: limiter}, "defaults:\n  send: allow\n", auth.ScopeSend)
		result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
		assertToolErrorReason(t, result, tc.wantCode, tc.wantReason)
	}
}

func TestAuditFailureFailsClosed(t *testing.T) {
	connectorServer := &countingConnector{ConnectorServiceServer: fake.New()}
	session := newSecuritySession(t, connectorServer, harnessOptions{audit: failingAudit{}}, "defaults:\n  send: allow\n", auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolError(t, result, codeInternal)
	if connectorServer.sendCount() != 0 {
		t.Fatal("send proceeded without an audit record")
	}
}

func TestIdempotencyKeyValidation(t *testing.T) {
	session := newSecuritySession(t, nil, harnessOptions{}, "defaults:\n  send: allow\n", auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{
		"chat_id": demoAlice, "text": "hello", "idempotency_key": "bad key!",
	})
	assertToolError(t, result, codeInvalidArgument)
	result = callTool(t, session, "send_message", map[string]any{
		"chat_id": demoAlice, "text": "hello", "idempotency_key": strings.Repeat("x", 129),
	})
	assertToolError(t, result, codeInvalidArgument)
}

func TestTraceparentIsAudited(t *testing.T) {
	auditor := &recordingAudit{}
	server := newGatewayWithOptions(t, nil, harnessOptions{
		verifier: sendScopeVerifier(),
		audit:    auditor,
		policy:   mustPolicy(t, "defaults:\n  send: allow\n"),
	})
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	session := connectMCPWithElicitation(t, server.URL+"/mcp",
		func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return nil, errors.New("unexpected")
		},
		map[string]string{"traceparent": "00-" + traceID + "-00f067aa0ba902b7-01"},
	)
	if result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"}); result.IsError {
		t.Fatalf("send failed: %s", resultText(result))
	}
	entries := auditor.snapshot()
	if len(entries) != 1 || entries[0].TraceID != traceID {
		t.Fatalf("audit entries = %+v", entries)
	}
}

func TestConfirmationAccept(t *testing.T) {
	connectorServer := &countingConnector{ConnectorServiceServer: fake.New()}
	key := make([]byte, 32)
	confirmation, err := NewConfirmation(key, 5*time.Minute, time.Now)
	if err != nil {
		t.Fatalf("NewConfirmation: %v", err)
	}
	document := "defaults:\n  send: deny\nrules:\n  - match: { chat: \"" + demoAlice + "\" }\n    send: confirm\n"
	server := newGatewayWithOptions(t, connectorServer, harnessOptions{
		verifier:      sendScopeVerifier(),
		policy:        mustPolicy(t, document),
		confirmations: confirmation,
	})
	calls := 0
	session := connectMCPWithElicitation(t, server.URL+"/mcp", func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		calls++
		if !strings.Contains(req.Params.Message, demoAlice) {
			t.Errorf("elicitation message does not name the chat: %q", req.Params.Message)
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}, nil)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	if result.IsError {
		t.Fatalf("confirmed send failed: %s", resultText(result))
	}
	if calls != 1 || connectorServer.sendCount() != 1 {
		t.Fatalf("elicitation calls = %d, sends = %d", calls, connectorServer.sendCount())
	}
}

func TestConfirmationDecline(t *testing.T) {
	connectorServer := &countingConnector{ConnectorServiceServer: fake.New()}
	key := make([]byte, 32)
	confirmation, err := NewConfirmation(key, 5*time.Minute, time.Now)
	if err != nil {
		t.Fatalf("NewConfirmation: %v", err)
	}
	document := "rules:\n  - match: { chat: \"" + demoAlice + "\" }\n    send: confirm\n"
	server := newGatewayWithOptions(t, connectorServer, harnessOptions{
		verifier:      sendScopeVerifier(),
		policy:        mustPolicy(t, document),
		confirmations: confirmation,
	})
	session := connectMCPWithElicitation(t, server.URL+"/mcp", func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "decline"}, nil
	}, nil)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, "confirmation_declined")
	if connectorServer.sendCount() != 0 {
		t.Fatal("declined confirmation sent a message")
	}
}

func TestConfirmationUnavailableFailsClosed(t *testing.T) {
	document := "rules:\n  - match: { chat: \"" + demoAlice + "\" }\n    send: confirm\n"
	session := newSecuritySession(t, nil, harnessOptions{}, document, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, "confirmation_unavailable")
}

func TestKindResolutionForTelegramChannel(t *testing.T) {
	connectorServer := &telegramConnector{kind: connectorv1.ChatKind_CHAT_KIND_GROUP}
	document := "defaults:\n  send: allow\nrules:\n  - match: { kind: group }\n    send: deny\n"
	session := newSecuritySession(t, connectorServer, harnessOptions{accountID: "tg:personal"}, document, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{"chat_id": "tg:personal:channel:42", "text": "hello"})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonRuleDeny)
}

func TestKillSwitchHotReload(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/policy.yaml"
	if err := os.WriteFile(path, []byte("defaults:\n  send: allow\n"), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	manager, err := policy.NewManager(policy.ManagerOptions{Path: path, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	session := newSecuritySession(t, nil, harnessOptions{policy: manager}, "", auth.ScopeRead, auth.ScopeSend)
	if result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "one"}); result.IsError {
		t.Fatalf("first send failed: %s", resultText(result))
	}
	if err := os.WriteFile(path, []byte("read_only: true\n"), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	if err := manager.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	result := callTool(t, session, "send_message", map[string]any{"chat_id": demoAlice, "text": "two"})
	assertToolErrorReason(t, result, codePolicyDenied, policy.ReasonReadOnly)
}

func assertToolErrorReason(t *testing.T, result *mcp.CallToolResult, code, reason string) {
	t.Helper()
	assertToolError(t, result, code)
	envelope := decodeStructured[errorEnvelope](t, result)
	if envelope.Error == nil || envelope.Error.Reason != reason {
		t.Fatalf("error reason = %+v, want %q", envelope.Error, reason)
	}
}
