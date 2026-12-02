package gateway

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/media"
)

const fixtureMediaID = "wa:demo:alice@s.whatsapp.net#alice-m0010#media"

func mediaHarnessOptions(t *testing.T) harnessOptions {
	t.Helper()
	cache, err := media.New(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatalf("media.New: %v", err)
	}
	return harnessOptions{
		mediaCache:  cache,
		mediaConfig: MediaConfig{InlineMaxBytes: 1 << 20, UploadMaxBytes: 1 << 20, DownloadMaxBytes: 1 << 20, ResourceMaxBytes: 1 << 20},
	}
}

func TestMCPGetMediaInlineAndLink(t *testing.T) {
	opts := mediaHarnessOptions(t)
	session := newSecuritySession(t, nil, opts, "defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead, auth.ScopeMedia)

	result := callTool(t, session, "get_media", map[string]any{
		"media_id":   fixtureMediaID,
		"mime_type":  "image/jpeg",
		"size_bytes": 12345,
	})
	if result.IsError {
		t.Fatalf("get_media failed: %s", resultText(result))
	}
	output := decodeStructured[getMediaOutput](t, result)
	if output.Media == nil || !output.Media.Inline || output.Media.MIMEType != "image/jpeg" {
		t.Fatalf("inline output = %+v", output.Media)
	}
	if output.Media.URI != mediaResourceURI(fixtureMediaID) {
		t.Fatalf("uri = %q", output.Media.URI)
	}
	var imageContent *mcp.ImageContent
	for _, content := range result.Content {
		if image, ok := content.(*mcp.ImageContent); ok {
			imageContent = image
		}
	}
	if imageContent == nil || len(imageContent.Data) == 0 {
		t.Fatalf("no inline image content: %+v", result.Content)
	}
	if _, _, found := mustCachedMedia(t, opts.mediaCache, fixtureMediaID); !found {
		t.Fatal("inline media was not cached")
	}

	linkMediaID := "wa:demo:alice@s.whatsapp.net#alice-m0020#media"
	link := callTool(t, session, "get_media", map[string]any{
		"media_id":   linkMediaID,
		"mime_type":  "application/pdf",
		"size_bytes": 999,
	})
	if link.IsError {
		t.Fatalf("get_media link failed: %s", resultText(link))
	}
	linkOutput := decodeStructured[getMediaOutput](t, link)
	if linkOutput.Media.Inline {
		t.Fatalf("pdf media was inlined: %+v", linkOutput.Media)
	}
	var resourceLink *mcp.ResourceLink
	for _, content := range link.Content {
		if value, ok := content.(*mcp.ResourceLink); ok {
			resourceLink = value
		}
	}
	if resourceLink == nil || resourceLink.URI != mediaResourceURI(linkMediaID) {
		t.Fatalf("no resource link: %+v", link.Content)
	}

	assertToolError(t, callTool(t, session, "get_media", map[string]any{
		"media_id": "wa:demo:alice@s.whatsapp.net#missing#media",
	}), codeNotFound)
}

func TestMCPGetMediaRequiresMediaScope(t *testing.T) {
	session := newSecuritySession(t, nil, mediaHarnessOptions(t), "defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead)
	assertToolError(t, callTool(t, session, "get_media", map[string]any{"media_id": fixtureMediaID}), codePermissionDenied)
}

func TestMCPSendMedia(t *testing.T) {
	session := newSecuritySession(t, nil, harnessOptions{}, "defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead, auth.ScopeSend)
	result := callTool(t, session, "send_media", map[string]any{
		"chat_id":         "wa:demo:alice@s.whatsapp.net",
		"kind":            "document",
		"data":            base64.StdEncoding.EncodeToString([]byte("hello media")),
		"mime_type":       "text/plain",
		"file_name":       "hello.txt",
		"caption":         "a caption",
		"idempotency_key": "media-1",
	})
	if result.IsError {
		t.Fatalf("send_media failed: %s", resultText(result))
	}
	output := decodeStructured[sendMediaOutput](t, result)
	if output.MessageID == "" || output.SizeBytes != len("hello media") || output.Kind != "document" {
		t.Fatalf("output = %+v", output)
	}
	if text := resultText(result); strings.Contains(text, "a caption") {
		t.Fatalf("summary leaked the caption: %q", text)
	}

	// Retrying the same key must return the original message.
	retry := callTool(t, session, "send_media", map[string]any{
		"chat_id":         "wa:demo:alice@s.whatsapp.net",
		"kind":            "document",
		"data":            base64.StdEncoding.EncodeToString([]byte("hello media")),
		"mime_type":       "text/plain",
		"file_name":       "hello.txt",
		"idempotency_key": "media-1",
	})
	retryOutput := decodeStructured[sendMediaOutput](t, retry)
	if retryOutput.MessageID != output.MessageID {
		t.Fatalf("retry message = %q, want %q", retryOutput.MessageID, output.MessageID)
	}

	assertToolError(t, callTool(t, session, "send_media", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net", "kind": "document", "data": "!!not-base64!!",
	}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "send_media", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net", "kind": "poll", "data": "aGVsbG8=",
	}), codeInvalidArgument)
}

func TestMCPSendMediaPolicyDenied(t *testing.T) {
	session := newSecuritySession(t, nil, harnessOptions{}, "defaults:\n  read: allow\n  send: deny\n", auth.ScopeSend)
	assertToolError(t, callTool(t, session, "send_media", map[string]any{
		"chat_id": "wa:demo:alice@s.whatsapp.net",
		"kind":    "document",
		"data":    base64.StdEncoding.EncodeToString([]byte("hello")),
	}), codePolicyDenied)
}

func mustCachedMedia(t *testing.T, cache *media.Cache, mediaID string) ([]byte, media.Metadata, bool) {
	t.Helper()
	data, meta, found, err := cache.Get(mediaID)
	if err != nil {
		t.Fatalf("cache Get: %v", err)
	}
	return data, meta, found
}

func mediaResourceURI(mediaID string) string {
	return MediaResourceURI(mediaID)
}

func TestMCPSendMediaConfirmation(t *testing.T) {
	connectorServer := &countingConnector{ConnectorServiceServer: fake.New()}
	confirmation, err := NewConfirmation(make([]byte, 32), 5*time.Minute, time.Now)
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
		if !strings.Contains(req.Params.Message, demoAlice) || !strings.Contains(req.Params.Message, "document") {
			t.Errorf("elicitation message = %q", req.Params.Message)
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}, nil)
	result := callTool(t, session, "send_media", map[string]any{
		"chat_id":   demoAlice,
		"kind":      "document",
		"data":      base64.StdEncoding.EncodeToString([]byte("confirmed media")),
		"mime_type": "text/plain",
		"file_name": "note.txt",
		"caption":   "caption",
	})
	if result.IsError {
		t.Fatalf("confirmed media send failed: %s", resultText(result))
	}
	if calls != 1 || connectorServer.sendCount() != 1 {
		t.Fatalf("elicitation calls = %d, sends = %d", calls, connectorServer.sendCount())
	}
}

func TestMCPSendMediaAuditIsRedacted(t *testing.T) {
	auditor := &recordingAudit{}
	session := newSecuritySession(t, nil, harnessOptions{audit: auditor},
		"defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead, auth.ScopeSend)
	payload := base64.StdEncoding.EncodeToString([]byte("secret bytes"))
	result := callTool(t, session, "send_media", map[string]any{
		"chat_id":   demoAlice,
		"kind":      "document",
		"data":      payload,
		"mime_type": "text/plain",
		"file_name": "secret.txt",
		"caption":   "a secret caption",
	})
	if result.IsError {
		t.Fatalf("send_media failed: %s", resultText(result))
	}
	entries := auditor.snapshot()
	if len(entries) != 1 || entries[0].Tool != "send_media" {
		t.Fatalf("audit entries = %+v", entries)
	}
	preview := string(entries[0].ArgsPreview)
	if strings.Contains(preview, "secret bytes") || strings.Contains(preview, payload) || strings.Contains(preview, "a secret caption") {
		t.Fatalf("audit preview leaked media content: %s", preview)
	}
	if !strings.Contains(preview, "size_bytes") || !strings.Contains(preview, "caption_length") {
		t.Fatalf("audit preview = %s", preview)
	}
}
