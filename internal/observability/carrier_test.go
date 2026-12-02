package observability

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestMetaCarrierExtractsTraceContext(t *testing.T) {
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	carrier := MetaCarrier{
		"traceparent": traceparent,
		"tracestate":  "vendor=value",
		"baggage":     "key=value",
	}
	ctx := otel.GetTextMapPropagator().Extract(context.Background(), carrier)
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		t.Fatal("expected a valid remote span context")
	}
	if got := spanContext.TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace id = %s", got)
	}
	if got := spanContext.SpanID().String(); got != "00f067aa0ba902b7" {
		t.Fatalf("span id = %s", got)
	}
	if got := spanContext.TraceState().String(); got != "vendor=value" {
		t.Fatalf("tracestate = %q", got)
	}
}

func TestMetaCarrierIgnoresNonString(t *testing.T) {
	carrier := MetaCarrier{"traceparent": 42}
	if got := carrier.Get("traceparent"); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}
