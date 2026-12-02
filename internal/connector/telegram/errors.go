package telegram

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tgerr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

func capabilityUnsupported(message string) error {
	st := status.New(codes.FailedPrecondition, message)
	withDetails, err := st.WithDetails(&errdetails.ErrorInfo{Reason: "CAPABILITY_UNSUPPORTED"})
	if err != nil {
		return st.Err()
	}
	return withDetails.Err()
}

func invalidArgument(message string) error {
	return status.Error(codes.InvalidArgument, message)
}

func notFound(message string) error {
	return status.Error(codes.NotFound, message)
}

func permissionDenied(message string) error {
	return status.Error(codes.PermissionDenied, message)
}

func statusInternal(error) error {
	return status.Error(codes.Internal, "internal error")
}

// rpcError records FLOOD_WAIT metrics before mapping the error to a stable
// gRPC status.
func (s *Service) rpcError(err error) error {
	if duration, ok := tgerr.AsFloodWait(err); ok {
		s.metrics.ObserveFloodWait(s.accountID, "telegram", duration.Seconds())
	}
	return rpcError(err)
}

// rpcError maps Telegram and context errors to stable gRPC codes without
// forwarding platform messages, which may contain untrusted data.
func rpcError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "request canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "request timeout")
	}
	if duration, ok := tgerr.AsFloodWait(err); ok {
		st := status.New(codes.ResourceExhausted, "telegram rate limit exceeded")
		withDetails, detailErr := st.WithDetails(&errdetails.RetryInfo{
			RetryDelay: durationpb.New(clampRetry(duration)),
		})
		if detailErr != nil {
			return st.Err()
		}
		return withDetails.Err()
	}
	if telegram.IsAuthLost(err) {
		return status.Error(codes.Unauthenticated, "telegram session is no longer authorized")
	}
	switch {
	case tgerr.Is(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID", "PEER_ID_INVALID",
		"USER_ID_INVALID", "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID",
		"MSG_ID_INVALID", "MESSAGE_ID_INVALID"):
		return notFound("telegram peer or message not found")
	case tgerr.Is(err, "CHAT_ADMIN_REQUIRED", "CHAT_WRITE_FORBIDDEN", "CHANNEL_PUBLIC_GROUP_NA"):
		return permissionDenied("telegram denied the operation")
	case tgerr.Is(err, "MESSAGE_TOO_LONG", "MESSAGE_EMPTY", "REPLY_TO_MSG_ID_INVALID"):
		return invalidArgument("telegram rejected the message")
	default:
		return status.Error(codes.Internal, "telegram operation failed")
	}
}

func clampRetry(duration time.Duration) time.Duration {
	if duration < time.Second {
		return time.Second
	}
	if duration > 14*24*time.Hour {
		return 14 * 24 * time.Hour
	}
	return duration
}
