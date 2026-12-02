package gateway

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

type traceIDKey struct{}

// withTraceContext extracts the W3C trace id from traceparent and exposes it to
// handlers so audit rows can be correlated with upstream traces.
func withTraceContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if traceID := parseTraceparent(r.Header.Get("traceparent")); traceID != "" {
			r = r.WithContext(context.WithValue(r.Context(), traceIDKey{}, traceID))
		}
		next.ServeHTTP(w, r)
	})
}

// traceIDFromContext returns the trace id stored by withTraceContext, or the
// active OpenTelemetry span's trace id when tracing is enabled.
func traceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		return spanContext.TraceID().String()
	}
	if value, ok := ctx.Value(traceIDKey{}).(string); ok {
		return value
	}
	return ""
}

// parseTraceparent validates a W3C traceparent header and returns its trace id.
// Invalid or all-zero values are ignored.
func parseTraceparent(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "-")
	if len(parts) != 4 || len(parts[0]) != 2 || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return ""
	}
	if _, err := hex.DecodeString(parts[0]); err != nil || parts[0] == "ff" {
		return ""
	}
	if _, err := hex.DecodeString(parts[1]); err != nil || parts[1] == strings.Repeat("0", 32) {
		return ""
	}
	if _, err := hex.DecodeString(parts[2]); err != nil {
		return ""
	}
	if _, err := hex.DecodeString(parts[3]); err != nil {
		return ""
	}
	return parts[1]
}
