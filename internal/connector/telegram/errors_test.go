package telegram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gotd/td/tgerr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/observability"
)

func TestRPCErrorFloodWait(t *testing.T) {
	err := rpcError(tgerr.New(420, "FLOOD_WAIT_60"))
	st := status.Convert(err)
	if st.Code() != codes.ResourceExhausted {
		t.Fatalf("code = %v", st.Code())
	}
	var found bool
	for _, detail := range st.Details() {
		if retry, ok := detail.(*errdetails.RetryInfo); ok {
			found = true
			if retry.GetRetryDelay().AsDuration().Seconds() != 60 {
				t.Fatalf("retry = %v", retry.GetRetryDelay())
			}
		}
	}
	if !found {
		t.Fatal("RetryInfo missing")
	}
}

func TestRPCErrorMapping(t *testing.T) {
	if got := status.Code(rpcError(tgerr.New(400, "PEER_ID_INVALID"))); got != codes.NotFound {
		t.Fatalf("peer code = %v", got)
	}
	if got := status.Code(rpcError(tgerr.New(403, "CHAT_ADMIN_REQUIRED"))); got != codes.PermissionDenied {
		t.Fatalf("permission code = %v", got)
	}
	if got := status.Code(rpcError(tgerr.New(400, "MESSAGE_TOO_LONG"))); got != codes.InvalidArgument {
		t.Fatalf("argument code = %v", got)
	}
	if got := status.Code(rpcError(errors.New("boom"))); got != codes.Internal {
		t.Fatalf("internal code = %v", got)
	}
}

func TestCapabilityUnsupported(t *testing.T) {
	st := status.Convert(capabilityUnsupported("nope"))
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("code = %v", st.Code())
	}
	var found bool
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == "CAPABILITY_UNSUPPORTED" {
			found = true
		}
	}
	if !found {
		t.Fatal("ErrorInfo reason missing")
	}
}

func TestAllowlist(t *testing.T) {
	service := NewService("tg:test", "user", []string{"tg:test:user:1"}, nil, nil)
	if !service.isAllowed("tg:test:user:1") {
		t.Fatal("allowed chat rejected")
	}
	if service.isAllowed("tg:test:user:2") {
		t.Fatal("unlisted chat allowed")
	}
}

func TestEmptyAllowlistAllowsAnyChat(t *testing.T) {
	for _, allowlist := range [][]string{nil, {}} {
		service := NewService("tg:test", "user", allowlist, nil, nil)
		if !service.isAllowed("tg:test:user:2") {
			t.Fatalf("empty allowlist %#v rejected an unlisted chat", allowlist)
		}
	}
}

func TestSendDeniesRecipientOutsideAllowlist(t *testing.T) {
	service := NewService("tg:test", "user", []string{"tg:test:user:1"}, nil, nil)
	_, err := service.Send(context.Background(), &connectorv1.SendRequest{
		AccountId:      "tg:test",
		ChatId:         "tg:test:user:2",
		IdempotencyKey: "key-1",
		Content:        &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "hi"}},
	})
	if got := status.Code(err); got != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied (err = %v)", got, err)
	}
}

func TestServiceRPCErrorRecordsFloodWaitMetric(t *testing.T) {
	metrics := observability.NewMetrics("dev", "test")
	service := &Service{accountID: "tg:test", metrics: metrics}
	_ = service.rpcError(tgerr.New(420, "FLOOD_WAIT_30"))

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(recorder.Body)
	if err != nil {
		t.Fatalf("read metrics: %v", err)
	}
	if !strings.Contains(string(body), `flood_wait_seconds_count{account="tg:test",connector="telegram"} 1`) {
		t.Fatalf("flood wait metric missing:\n%s", body)
	}
}
