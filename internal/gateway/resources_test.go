package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
)

func TestMCPResourcesListAndRead(t *testing.T) {
	session := newSecuritySession(t, nil, mediaHarnessOptions(t),
		"defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead, auth.ScopeMedia)
	ctx := context.Background()

	resources := make([]*mcp.Resource, 0)
	for resource, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatalf("Resources: %v", err)
		}
		resources = append(resources, resource)
	}
	if len(resources) != 1 || resources[0].URI != accountsResourceURI {
		t.Fatalf("resources = %+v", resources)
	}
	templates := make([]*mcp.ResourceTemplate, 0)
	for template, err := range session.ResourceTemplates(ctx, nil) {
		if err != nil {
			t.Fatalf("ResourceTemplates: %v", err)
		}
		templates = append(templates, template)
	}
	if len(templates) != 3 {
		t.Fatalf("templates = %d, want 3", len(templates))
	}

	accounts := readResourceJSON[listAccountsOutput](t, session, accountsResourceURI)
	if len(accounts.Accounts) != 1 || accounts.Accounts[0].AccountID != "wa:demo" {
		t.Fatalf("accounts = %+v", accounts.Accounts)
	}

	chat := readResourceJSON[getChatOutput](t, session, ChatResourceURI("wa:demo:alice@s.whatsapp.net"))
	if chat.Chat == nil || chat.Chat.ID != "wa:demo:alice@s.whatsapp.net" || len(chat.Participants) < 2 {
		t.Fatalf("chat = %+v", chat)
	}

	messages := readResourceJSON[getMessagesOutput](t, session, MessagesResourceURI("wa:demo:alice@s.whatsapp.net")+"?limit=5")
	if len(messages.Messages) != 5 {
		t.Fatalf("messages = %d, want 5", len(messages.Messages))
	}

	media, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mediaResourceURI(fixtureMediaID)})
	if err != nil {
		t.Fatalf("read media resource: %v", err)
	}
	if len(media.Contents) != 1 || len(media.Contents[0].Blob) == 0 || media.Contents[0].MIMEType == "" {
		t.Fatalf("media contents = %+v", media.Contents)
	}
}

func TestMCPResourcesRequireScope(t *testing.T) {
	session := newSecuritySession(t, nil, mediaHarnessOptions(t),
		"defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead)
	if _, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{
		URI: mediaResourceURI(fixtureMediaID),
	}); err == nil {
		t.Fatal("media resource read without media:read succeeded")
	}
}

func TestMCPResourceSubscriptionNotifies(t *testing.T) {
	opts := mediaHarnessOptions(t)
	opts.verifier = readVerifier()
	server, httpServer := newGatewayServerWithOptions(t, nil, opts)

	updates := make(chan string, 8)
	client := mcp.NewClient(&mcp.Implementation{Name: "msgmcp-resource-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, request *mcp.ResourceUpdatedNotificationRequest) {
			if request.Params != nil {
				updates <- request.Params.URI
			}
		},
	})
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   httpServer.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{base: http.DefaultTransport, token: testToken}, Timeout: 30 * time.Second},
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	chatID := "wa:demo:alice@s.whatsapp.net"
	uri := MessagesResourceURI(chatID)
	if err := session.Subscribe(context.Background(), &mcp.SubscribeParams{URI: uri}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	server.Notifier().NotifyEvent("wa:demo", "message.new", chatID)
	select {
	case got := <-updates:
		if got != uri {
			t.Fatalf("update uri = %q, want %q", got, uri)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resources/updated")
	}
}

func readResourceJSON[T any](t *testing.T, session *mcp.ClientSession, uri string) T {
	t.Helper()
	result, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("ReadResource(%s): %v", uri, err)
	}
	if len(result.Contents) != 1 || result.Contents[0].Text == "" {
		t.Fatalf("ReadResource(%s) contents = %+v", uri, result.Contents)
	}
	var output T
	if err := json.Unmarshal([]byte(result.Contents[0].Text), &output); err != nil {
		t.Fatalf("decode resource %s: %v", uri, err)
	}
	return output
}
