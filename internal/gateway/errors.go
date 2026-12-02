package gateway

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/NicoTF/instantmsg-mcp/internal/policy"
)

// Tool error codes returned in structuredContent.error.code.
const (
	codeInvalidArgument  = "invalid_argument"
	codeNotFound         = "not_found"
	codePermissionDenied = "permission_denied"
	codePolicyDenied     = "policy_denied"
	codeCapability       = "capability_unsupported"
	codeUnavailable      = "unavailable"
	codeRateLimited      = "rate_limited"
	codeCanceled         = "canceled"
	codeInternal         = "internal"
)

// ToolError is the structured error returned by every tool. It implements
// error so handlers can return it directly.
type ToolError struct {
	Code              string   `json:"code" jsonschema:"stable machine-readable error code"`
	Message           string   `json:"message" jsonschema:"safe human-readable error message"`
	Reason            string   `json:"reason,omitempty" jsonschema:"stable policy or limit reason, when applicable"`
	Retryable         bool     `json:"retryable,omitempty"`
	RetryAfterSeconds *float64 `json:"retry_after_seconds,omitempty"`
}

// Error implements error.
func (e *ToolError) Error() string {
	if e == nil {
		return "internal: internal error"
	}
	return e.Code + ": " + e.Message
}

func newToolError(code, message string) *ToolError {
	return &ToolError{Code: code, Message: message}
}

func invalidArgument(message string) *ToolError {
	return newToolError(codeInvalidArgument, message)
}

func invalidArgumentReason(reason, message string) *ToolError {
	return &ToolError{Code: codeInvalidArgument, Message: message, Reason: reason}
}

// policyDenied is returned when a policy rule, the kill switch or a volume
// guardrail blocks a write.
func policyDenied(reason, message string) *ToolError {
	return &ToolError{Code: codePolicyDenied, Message: message, Reason: reason}
}

// limitToolError maps a policy limiter failure to a structured tool error.
func limitToolError(err error) *ToolError {
	var limitErr *policy.LimitError
	if !errors.As(err, &limitErr) {
		return newToolError(codeInternal, "send limiter is unavailable")
	}
	if limitErr.Reason == policy.ReasonNewRecipient {
		return policyDenied(limitErr.Reason, "sending to a new recipient is not allowed by policy")
	}
	seconds := limitErr.RetryAfter.Seconds()
	return &ToolError{
		Code:              codeRateLimited,
		Message:           "send rate limit exceeded",
		Reason:            limitErr.Reason,
		Retryable:         true,
		RetryAfterSeconds: &seconds,
	}
}

// toolErrorFromGRPC maps connector errors to safe tool errors. Connector
// messages are deliberately not forwarded: they may contain platform data.
func toolErrorFromGRPC(err error) *ToolError {
	st := status.Convert(err)
	for _, detail := range st.Details() {
		switch value := detail.(type) {
		case *errdetails.ErrorInfo:
			if value.GetReason() == "CAPABILITY_UNSUPPORTED" {
				return newToolError(codeCapability, "account does not support this operation")
			}
		case *errdetails.RetryInfo:
			// Parsed below after the code switch.
		}
	}

	toolErr := &ToolError{}
	switch st.Code() {
	case codes.NotFound:
		toolErr.Code, toolErr.Message = codeNotFound, "requested resource was not found"
	case codes.InvalidArgument:
		toolErr.Code, toolErr.Message = codeInvalidArgument, "connector rejected the request as invalid"
	case codes.PermissionDenied, codes.Unauthenticated:
		toolErr.Code, toolErr.Message = codePermissionDenied, "connector denied the request"
	case codes.Unavailable, codes.DeadlineExceeded:
		toolErr.Code, toolErr.Message, toolErr.Retryable = codeUnavailable, "connector is unavailable", true
	case codes.ResourceExhausted:
		toolErr.Code, toolErr.Message, toolErr.Retryable = codeRateLimited, "connector rate limit exceeded", true
	case codes.Unimplemented:
		toolErr.Code, toolErr.Message = codeCapability, "account does not support this operation"
	case codes.FailedPrecondition:
		toolErr.Code, toolErr.Message = codeInternal, "connector rejected the operation"
	case codes.Canceled:
		toolErr.Code, toolErr.Message = codeCanceled, "request canceled"
	default:
		toolErr.Code, toolErr.Message = codeInternal, "internal error"
	}

	for _, detail := range st.Details() {
		if retry, ok := detail.(*errdetails.RetryInfo); ok && retry.GetRetryDelay() != nil {
			seconds := retry.GetRetryDelay().AsDuration().Seconds()
			toolErr.RetryAfterSeconds = &seconds
		}
	}
	return toolErr
}

// structuredErrorMiddleware guarantees that every failed tool call carries a
// structured error object, including failures produced by SDK input
// validation before a handler runs.
func structuredErrorMiddleware(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return result, err
			}
			callResult, ok := result.(*mcp.CallToolResult)
			if !ok || callResult == nil || !callResult.IsError {
				return result, nil
			}

			toolErr := &ToolError{Code: codeInternal, Message: "internal error"}
			if got := callResult.GetError(); got != nil {
				var structured *ToolError
				switch {
				case errors.As(got, &structured):
					toolErr = structured
				case isValidationError(got):
					toolErr = invalidArgument("invalid tool arguments")
					logger.Debug("tool argument validation failed", "tool", toolName(req), "error", got)
				default:
					logger.Error("tool call failed", "tool", toolName(req), "error", got)
				}
			}

			callResult.StructuredContent = map[string]any{"error": toolErr}
			callResult.Content = []mcp.Content{&mcp.TextContent{Text: toolErr.Error()}}
			return callResult, nil
		}
	}
}

func isValidationError(err error) bool {
	message := err.Error()
	return strings.Contains(message, "validating") || strings.Contains(message, "unmarshaling")
}

func toolName(req mcp.Request) string {
	if req == nil {
		return ""
	}
	params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok {
		return ""
	}
	return params.Name
}
