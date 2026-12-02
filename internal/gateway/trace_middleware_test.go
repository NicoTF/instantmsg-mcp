package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestToolSpanContinuesMetaTraceparent(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previousProvider := otel.GetTracerProvider()
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
		_ = provider.Shutdown(context.Background())
	})

	server := newGatewayHarness(t, nil, readVerifier())
	session := connectMCP(t, server.URL+"/mcp", testToken, nil)

	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "list_accounts",
		Meta: mcp.Meta{"traceparent": traceparent},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.GetError())
	}

	var toolSpan *tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if span.Name == "tools/call list_accounts" {
			copied := span
			toolSpan = &copied
			break
		}
	}
	if toolSpan == nil {
		t.Fatalf("tool span not exported; spans: %v", spanNames(exporter.GetSpans()))
	}
	if got := toolSpan.Parent.TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("parent trace id = %s", got)
	}
	if got := toolSpan.SpanContext.TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("tool trace id = %s", got)
	}
	if toolSpan.SpanKind != trace.SpanKindServer {
		t.Fatalf("span kind = %v, want server", toolSpan.SpanKind)
	}
}

func TestToolSpanUsesHTTPParentWhenMetaMissing(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		_ = provider.Shutdown(context.Background())
	})

	server := newGatewayHarness(t, nil, readVerifier())
	session := connectMCP(t, server.URL+"/mcp", testToken, nil)
	if result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_accounts"}); err != nil || result.IsError {
		t.Fatalf("CallTool: result=%v err=%v", result, err)
	}

	for _, span := range exporter.GetSpans() {
		if span.Name == "tools/call list_accounts" {
			if !span.Parent.IsValid() {
				t.Fatalf("tool span must continue the HTTP server span when _meta has no traceparent")
			}
			return
		}
	}
	t.Fatalf("tool span not exported; spans: %v", spanNames(exporter.GetSpans()))
}

func spanNames(spans []tracetest.SpanStub) string {
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}
	return strings.Join(names, ", ")
}
