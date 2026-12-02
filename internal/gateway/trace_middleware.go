package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/NicoTF/instantmsg-mcp/internal/observability"
)

// traceToolMiddleware starts one server span per MCP tool call and records its
// latency. Trace context is extracted from the 2026-07-28 per-request `_meta`
// W3C keys so a client's traceparent continues through the gateway and the
// connector gRPC calls.
func traceToolMiddleware(tracer trace.Tracer, metrics *observability.Metrics) mcp.Middleware {
	if tracer == nil {
		tracer = otel.Tracer("msgmcp/gateway")
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			name := toolName(req)
			ctx = extractMetaTraceContext(ctx, req)
			ctx, span := tracer.Start(ctx, "tools/call "+name,
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(toolAttributes(req, name)...),
			)
			defer span.End()

			start := time.Now()
			result, err := next(ctx, method, req)
			elapsed := time.Since(start)
			resultLabel, toolErr := toolResult(result, err)
			if toolErr != nil {
				span.RecordError(toolErr)
				span.SetStatus(codes.Error, toolErr.Code)
				span.SetAttributes(attribute.String("error.code", toolErr.Code))
			} else if err != nil {
				span.SetStatus(codes.Error, "tool call failed")
			}
			metrics.ObserveTool(name, resultLabel, elapsed.Seconds())
			return result, err
		}
	}
}

// extractMetaTraceContext applies the W3C trace keys carried in `_meta`. An
// absent or malformed header leaves the HTTP span (if any) as the parent.
func extractMetaTraceContext(ctx context.Context, req mcp.Request) context.Context {
	if req == nil {
		return ctx
	}
	meta := observability.MetaFromRequest(req.GetParams())
	if len(meta) == 0 || meta.Get("traceparent") == "" {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, meta)
}

func toolAttributes(req mcp.Request, name string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("mcp.method.name", "tools/call"),
		attribute.String("mcp.tool.name", name),
	}
	meta := observability.MetaFromRequest(req.GetParams())
	if version := meta.Get("io.modelcontextprotocol/protocolVersion"); version != "" {
		attrs = append(attrs, attribute.String("mcp.protocol.version", version))
	}
	return attrs
}

// toolResult classifies a tool result for spans and metrics.
func toolResult(result mcp.Result, err error) (string, *ToolError) {
	if err != nil {
		var toolErr *ToolError
		if errors.As(err, &toolErr) {
			return "error", toolErr
		}
		return "error", nil
	}
	callResult, ok := result.(*mcp.CallToolResult)
	if !ok || callResult == nil {
		return "ok", nil
	}
	if !callResult.IsError {
		return "ok", nil
	}
	var toolErr *ToolError
	if got := callResult.GetError(); got != nil {
		if errors.As(got, &toolErr) {
			return "error", toolErr
		}
	}
	return "error", nil
}
