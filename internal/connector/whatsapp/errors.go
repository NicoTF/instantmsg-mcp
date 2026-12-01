package whatsapp

import (
	"context"
	"errors"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

// ErrorInfo reasons used for account lifecycle failures.
const (
	reasonAccountBanned    = "ACCOUNT_BANNED"
	reasonAccountLoggedOut = "ACCOUNT_LOGGED_OUT"
)

func capabilityUnsupported(message string) error {
	return reasonError(codes.FailedPrecondition, message, "CAPABILITY_UNSUPPORTED")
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

func unavailable(message string) error {
	return status.Error(codes.Unavailable, message)
}

func unauthenticated(message string) error {
	return status.Error(codes.Unauthenticated, message)
}

func statusInternal(error) error {
	return status.Error(codes.Internal, "internal error")
}

// reasonError attaches a stable google.rpc.ErrorInfo reason to a status.
func reasonError(code codes.Code, message, reason string) error {
	st := status.New(code, message)
	withDetails, err := st.WithDetails(&errdetails.ErrorInfo{Reason: reason})
	if err != nil {
		return st.Err()
	}
	return withDetails.Err()
}

// rpcError maps whatsmeow and context errors to stable gRPC codes without
// forwarding platform messages, which may contain untrusted data.
func rpcError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "request timeout")
	case errors.Is(err, whatsmeow.ErrNotConnected),
		errors.Is(err, whatsmeow.ErrIQDisconnected),
		errors.Is(err, whatsmeow.ErrMessageTimedOut),
		errors.Is(err, whatsmeow.ErrIQTimedOut):
		return unavailable("WhatsApp connection is not available")
	case errors.Is(err, whatsmeow.ErrNotLoggedIn),
		errors.Is(err, store.ErrDeviceDeleted),
		errors.Is(err, whatsmeow.ErrIQNotAuthorized):
		return unauthenticated("WhatsApp session is no longer authorized")
	case errors.Is(err, whatsmeow.ErrIQRateOverLimit), errors.Is(err, whatsmeow.ErrIQResourceLimit):
		st := status.New(codes.ResourceExhausted, "WhatsApp rate limit exceeded")
		withDetails, detailErr := st.WithDetails(&errdetails.RetryInfo{
			RetryDelay: durationpb.New(30 * time.Second),
		})
		if detailErr != nil {
			return st.Err()
		}
		return withDetails.Err()
	case errors.Is(err, whatsmeow.ErrIQForbidden),
		errors.Is(err, whatsmeow.ErrNoPermissionInGroup),
		errors.Is(err, whatsmeow.ErrIQNotAllowed):
		return permissionDenied("WhatsApp denied the operation")
	case errors.Is(err, whatsmeow.ErrGroupNotFound),
		errors.Is(err, whatsmeow.ErrNotInGroup),
		errors.Is(err, whatsmeow.ErrIQNotFound):
		return notFound("WhatsApp chat not found")
	case errors.Is(err, whatsmeow.ErrUnknownServer),
		errors.Is(err, whatsmeow.ErrRecipientADJID),
		errors.Is(err, whatsmeow.ErrBroadcastListUnsupported),
		errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp),
		errors.Is(err, whatsmeow.ErrPhoneNumberTooShort),
		errors.Is(err, whatsmeow.ErrPhoneNumberIsNotInternational),
		errors.Is(err, whatsmeow.ErrIQBadRequest),
		errors.Is(err, whatsmeow.ErrIQNotAcceptable):
		return invalidArgument("WhatsApp rejected the request")
	case errors.Is(err, whatsmeow.ErrIQGone):
		return notFound("WhatsApp resource is no longer available")
	default:
		return status.Error(codes.Internal, "whatsapp operation failed")
	}
}
