package connectorsdk

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

type stubConnector struct {
	connectorv1.UnimplementedConnectorServiceServer
}

func (stubConnector) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return &connectorv1.DescribeResponse{
		Account: &connectorv1.AccountInfo{
			AccountId:   "wa:test",
			Connector:   "whatsapp",
			DisplayName: "Test",
			Status:      connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
			Capabilities: &connectorv1.Capabilities{
				HistoryFetch: true,
				MaxUploadMb:  16,
			},
		},
	}, nil
}

func TestDialInProcess(t *testing.T) {
	conn, stop, err := DialInProcess(context.Background(), stubConnector{})
	if err != nil {
		t.Fatalf("DialInProcess: %v", err)
	}
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := NewClient(conn)
	response, err := client.Describe(ctx, &connectorv1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if got := response.GetAccount().GetAccountId(); got != "wa:test" {
		t.Fatalf("account id = %q, want wa:test", got)
	}
	if got := response.GetAccount().GetCapabilities().GetMaxUploadMb(); got != 16 {
		t.Fatalf("max upload mb = %d, want 16", got)
	}

	if _, err := client.ListChats(ctx, &connectorv1.ListChatsRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("ListChats code = %v, want %v", status.Code(err), codes.Unimplemented)
	}

	// Cleanup must be safe to call more than once.
	stop()
}

func TestBufconnPropagatesTraceContext(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	conn, stop, err := DialInProcess(context.Background(), stubConnector{})
	if err != nil {
		t.Fatalf("DialInProcess: %v", err)
	}
	t.Cleanup(stop)
	client := NewClient(conn)

	ctx, parent := provider.Tracer("test").Start(context.Background(), "parent")
	if _, err := client.Describe(ctx, &connectorv1.DescribeRequest{}); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	parent.End()

	parentTraceID := parent.SpanContext().TraceID()
	var connectorSpan *tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if span.Name == "parent" {
			continue
		}
		if span.Parent.TraceID() == parentTraceID {
			copied := span
			connectorSpan = &copied
			break
		}
	}
	if connectorSpan == nil {
		t.Fatalf("connector span not linked to client trace; spans: %v", exporter.GetSpans())
	}
	if connectorSpan.SpanContext.TraceID() != parentTraceID {
		t.Fatalf("connector trace id = %s, want %s", connectorSpan.SpanContext.TraceID(), parentTraceID)
	}
}
