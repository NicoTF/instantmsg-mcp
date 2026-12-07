package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
)

type errorEnvelope struct {
	Error *ToolError `json:"error"`
}

func TestMCPToolsList(t *testing.T) {
	session := newAuthedSession(t, nil)
	want := map[string]bool{
		"list_accounts":   false,
		"list_chats":      false,
		"get_chat":        false,
		"get_messages":    false,
		"get_unread":      false,
		"search_messages": false,
		"search_contacts": false,
		"wait_for_events": false,
		"get_media":       false,
		"send_message":    false,
		"send_media":      false,
		"mark_read":       false,
	}
	readOnly := map[string]bool{
		"list_accounts":   true,
		"list_chats":      true,
		"get_chat":        true,
		"get_messages":    true,
		"get_unread":      true,
		"search_messages": true,
		"search_contacts": true,
		"wait_for_events": true,
		"get_media":       true,
	}
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatalf("Tools: %v", err)
		}
		if _, ok := want[tool.Name]; !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		want[tool.Name] = true
		if tool.OutputSchema == nil {
			t.Errorf("tool %q has no output schema", tool.Name)
		}
		switch {
		case tool.Annotations == nil:
			t.Errorf("tool %q has no annotations", tool.Name)
		case readOnly[tool.Name] && !tool.Annotations.ReadOnlyHint:
			t.Errorf("read tool %q is not marked read-only", tool.Name)
		case !readOnly[tool.Name] && tool.Annotations.ReadOnlyHint:
			t.Errorf("write tool %q is marked read-only", tool.Name)
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("tool %q missing", name)
		}
	}
}

func TestMCPListAccounts(t *testing.T) {
	session := newAuthedSession(t, nil)
	result := callTool(t, session, "list_accounts", nil)
	if result.IsError {
		t.Fatalf("list_accounts failed: %s", resultText(result))
	}
	output := decodeStructured[listAccountsOutput](t, result)
	if len(output.Accounts) != 1 {
		t.Fatalf("accounts = %+v", output.Accounts)
	}
	account := output.Accounts[0]
	if account.AccountID != "wa:demo" || account.Connector != "whatsapp" || account.Status != accountStatusConnected {
		t.Fatalf("account = %+v", account)
	}
	if !account.Capabilities.HistoryFetch || account.Capabilities.MaxUploadMB != 16 {
		t.Fatalf("capabilities = %+v", account.Capabilities)
	}
	if text := resultText(result); !strings.Contains(text, "1 account") {
		t.Fatalf("summary = %q", text)
	}
}

func TestMCPListChatsPaginationAndFilters(t *testing.T) {
	session := newAuthedSession(t, nil)

	first := callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "limit": 2})
	if first.IsError {
		t.Fatalf("list_chats failed: %s", resultText(first))
	}
	firstPage := decodeStructured[listChatsOutput](t, first)
	if len(firstPage.Chats) != 2 || firstPage.NextCursor == "" {
		t.Fatalf("first page = %+v", firstPage)
	}
	if text := resultText(first); strings.Contains(text, "Team") || strings.Contains(text, "Alice") {
		t.Fatalf("summary leaked a chat title: %q", text)
	}

	second := callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "cursor": firstPage.NextCursor})
	if second.IsError {
		t.Fatalf("second list_chats failed: %s", resultText(second))
	}
	secondPage := decodeStructured[listChatsOutput](t, second)
	if len(secondPage.Chats) != 1 || secondPage.NextCursor != "" {
		t.Fatalf("second page = %+v", secondPage)
	}
	seen := map[string]bool{}
	for _, chat := range append(firstPage.Chats, secondPage.Chats...) {
		if seen[chat.ID] {
			t.Fatalf("duplicate chat %q across pages", chat.ID)
		}
		seen[chat.ID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("saw %d chats, want 3", len(seen))
	}

	groupResult := callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "kind": "group"})
	group := decodeStructured[listChatsOutput](t, groupResult)
	if len(group.Chats) != 1 || group.Chats[0].Kind != chatKindGroup {
		t.Fatalf("group filter = %+v", group.Chats)
	}

	unreadResult := callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "unread_only": true})
	unread := decodeStructured[listChatsOutput](t, unreadResult)
	if len(unread.Chats) != 2 {
		t.Fatalf("unread filter returned %d chats", len(unread.Chats))
	}

	queryResult := callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "query": "team"})
	query := decodeStructured[listChatsOutput](t, queryResult)
	if len(query.Chats) != 1 || query.Chats[0].Title != "Team" {
		t.Fatalf("query filter = %+v", query.Chats)
	}

	assertToolError(t, callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "cursor": "not-a-cursor"}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "limit": 101}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "list_chats", map[string]any{"account_id": "missing"}), codeNotFound)
	assertToolError(t, callTool(t, session, "list_chats", map[string]any{"account_id": "wa:demo", "kind": "bogus"}), codeInvalidArgument)
}

func TestMCPGetChat(t *testing.T) {
	session := newAuthedSession(t, nil)
	result := callTool(t, session, "get_chat", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net"})
	if result.IsError {
		t.Fatalf("get_chat failed: %s", resultText(result))
	}
	output := decodeStructured[getChatOutput](t, result)
	if output.Chat == nil || output.Chat.ID != "wa:demo:alice@s.whatsapp.net" {
		t.Fatalf("chat = %+v", output.Chat)
	}
	if len(output.Participants) != 2 {
		t.Fatalf("participants = %+v", output.Participants)
	}
	if text := resultText(result); strings.Contains(text, "Alice") {
		t.Fatalf("summary leaked a title: %q", text)
	}

	assertToolError(t, callTool(t, session, "get_chat", map[string]any{"chat_id": "wa:demo:missing"}), codeNotFound)
	assertToolError(t, callTool(t, session, "get_chat", map[string]any{"chat_id": "bad"}), codeInvalidArgument)
}

func TestMCPGetMessagesPaginationAndFields(t *testing.T) {
	session := newAuthedSession(t, nil)

	first := callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net", "limit": 100})
	if first.IsError {
		t.Fatalf("get_messages failed: %s", resultText(first))
	}
	firstPage := decodeStructured[getMessagesOutput](t, first)
	if len(firstPage.Messages) != 100 || firstPage.NextCursor == "" {
		t.Fatalf("first page: %d messages, next=%q", len(firstPage.Messages), firstPage.NextCursor)
	}
	if !firstPage.Messages[0].Timestamp.After(firstPage.Messages[1].Timestamp) {
		t.Fatal("messages are not newest first")
	}
	if text := resultText(first); strings.Contains(text, "fixture") {
		t.Fatalf("summary leaked message text: %q", text)
	}
	encoded, err := json.Marshal(first.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	if strings.Contains(string(encoded), `"raw"`) {
		t.Fatalf("structured content exposes raw payload: %s", encoded)
	}

	var sawMedia, sawEdited, sawDeleted bool
	for _, message := range firstPage.Messages {
		sawMedia = sawMedia || message.MediaRef != nil
		sawEdited = sawEdited || message.EditedAt != nil
		sawDeleted = sawDeleted || message.Deleted
	}
	if !sawMedia || !sawEdited || !sawDeleted {
		t.Fatalf("fixture coverage: media=%v edited=%v deleted=%v", sawMedia, sawEdited, sawDeleted)
	}

	second := callTool(t, session, "get_messages", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net",
		"cursor":  firstPage.NextCursor,
	})
	if second.IsError {
		t.Fatalf("second page failed: %s", resultText(second))
	}
	secondPage := decodeStructured[getMessagesOutput](t, second)
	if len(secondPage.Messages) != 30 || secondPage.NextCursor != "" {
		t.Fatalf("second page: %d messages, next=%q", len(secondPage.Messages), secondPage.NextCursor)
	}

	defaultPage := decodeStructured[getMessagesOutput](t, callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net"}))
	if len(defaultPage.Messages) != 50 {
		t.Fatalf("default limit returned %d messages, want 50", len(defaultPage.Messages))
	}

	cutoff := firstPage.Messages[10].Timestamp.Format(time.RFC3339Nano)
	before := decodeStructured[getMessagesOutput](t, callTool(t, session, "get_messages", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net",
		"before":  cutoff,
	}))
	for _, message := range before.Messages {
		if !message.Timestamp.Before(firstPage.Messages[10].Timestamp) {
			t.Fatalf("before filter returned %s", message.Timestamp)
		}
	}

	assertToolError(t, callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net", "limit": 101}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net", "before": "yesterday"}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:missing"}), codeNotFound)
	assertToolError(t, callTool(t, session, "get_messages", map[string]any{"chat_id": "wa:demo:alice@s.whatsapp.net", "cursor": "bad"}), codeInvalidArgument)
}

func TestMCPStructuredInputValidation(t *testing.T) {
	session := newAuthedSession(t, nil)
	assertToolError(t, callTool(t, session, "get_messages", nil), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "get_unread", nil), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "get_chat", map[string]any{}), codeInvalidArgument)
}

type failingConnector struct {
	connectorv1.UnimplementedConnectorServiceServer
}

func (failingConnector) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return nil, status.Error(codes.Unavailable, "down")
}

func TestMCPListAccountsOffline(t *testing.T) {
	session := newAuthedSession(t, failingConnector{})
	result := callTool(t, session, "list_accounts", nil)
	if result.IsError {
		t.Fatalf("list_accounts failed: %s", resultText(result))
	}
	output := decodeStructured[listAccountsOutput](t, result)
	if len(output.Accounts) != 1 || output.Accounts[0].Status != accountStatusOffline {
		t.Fatalf("accounts = %+v", output.Accounts)
	}
	if output.Accounts[0].Error == nil || output.Accounts[0].Error.Code != codeUnavailable {
		t.Fatalf("account error = %+v", output.Accounts[0].Error)
	}
	if text := resultText(result); !strings.Contains(text, "unavailable") {
		t.Fatalf("summary = %q", text)
	}
}

func assertToolError(t *testing.T, result *mcp.CallToolResult, code string) {
	t.Helper()
	if result == nil || !result.IsError {
		t.Fatalf("result is not an error: %+v", result)
	}
	envelope := decodeStructured[errorEnvelope](t, result)
	if envelope.Error == nil {
		t.Fatalf("error envelope is empty: %+v", result.StructuredContent)
	}
	if envelope.Error.Code != code {
		t.Fatalf("error code = %q, want %q (%+v)", envelope.Error.Code, code, envelope.Error)
	}
	if strings.TrimSpace(envelope.Error.Message) == "" {
		t.Fatal("error message is empty")
	}
}

func newToolSession(t *testing.T, scopes ...string) *mcp.ClientSession {
	t.Helper()
	verifier := staticVerifier{
		token: testToken,
		info: &auth.TokenInfo{
			Scopes:     scopes,
			Expiration: time.Now().Add(time.Hour),
			UserID:     "test-token-id",
		},
	}
	server := newGatewayHarness(t, nil, verifier)
	return connectMCP(t, server.URL+"/mcp", testToken, nil)
}

func TestMCPSendMessage(t *testing.T) {
	session := newToolSession(t, auth.ScopeRead, auth.ScopeSend)
	result := callTool(t, session, "send_message", map[string]any{
		"chat_id":         "wa:demo:alice@s.whatsapp.net",
		"text":            "hello from test",
		"reply_to_id":     "wa:demo:alice-m0001",
		"idempotency_key": "key-1",
	})
	if result.IsError {
		t.Fatalf("send_message failed: %s", resultText(result))
	}
	output := decodeStructured[sendMessageOutput](t, result)
	if output.MessageID == "" || output.Timestamp == nil {
		t.Fatalf("output = %+v", output)
	}
	if text := resultText(result); strings.Contains(text, "hello from test") {
		t.Fatalf("summary leaked message text: %q", text)
	}

	assertToolError(t, callTool(t, session, "send_message", map[string]any{
		"chat_id": "wa:demo:missing", "text": "hello",
	}), codeNotFound)
	assertToolError(t, callTool(t, session, "send_message", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net", "text": "",
	}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "send_message", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net", "text": "hello", "format": "html",
	}), codeInvalidArgument)
}

func TestMCPSendRequiresSendScope(t *testing.T) {
	session := newToolSession(t, auth.ScopeRead)
	assertToolError(t, callTool(t, session, "send_message", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net", "text": "hello",
	}), codePermissionDenied)
}

func TestMCPMarkRead(t *testing.T) {
	session := newToolSession(t, auth.ScopeRead, auth.ScopeSend)
	result := callTool(t, session, "mark_read", map[string]any{
		"chat_id":          "wa:demo:alice@s.whatsapp.net",
		"up_to_message_id": "wa:demo:alice-m0001",
	})
	if result.IsError {
		t.Fatalf("mark_read failed: %s", resultText(result))
	}
	output := decodeStructured[markReadOutput](t, result)
	if output.AcknowledgedAt == nil {
		t.Fatalf("output = %+v", output)
	}
	assertToolError(t, callTool(t, session, "mark_read", map[string]any{"chat_id": "wa:demo:missing"}), codeNotFound)
}
