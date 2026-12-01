package whatsapp

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow"
	wmstore "go.mau.fi/whatsmeow/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRPCError(t *testing.T) {
	tests := []struct {
		err  error
		want codes.Code
	}{
		{nil, codes.OK},
		{context.Canceled, codes.Canceled},
		{context.DeadlineExceeded, codes.DeadlineExceeded},
		{whatsmeow.ErrNotConnected, codes.Unavailable},
		{whatsmeow.ErrNotLoggedIn, codes.Unauthenticated},
		{wmstore.ErrDeviceDeleted, codes.Unauthenticated},
		{whatsmeow.ErrNoPermissionInGroup, codes.PermissionDenied},
		{whatsmeow.ErrGroupNotFound, codes.NotFound},
		{whatsmeow.ErrUnknownServer, codes.InvalidArgument},
		{whatsmeow.ErrIQRateOverLimit, codes.ResourceExhausted},
		{errors.New("boom"), codes.Internal},
	}
	for _, test := range tests {
		if got := status.Code(rpcError(test.err)); got != test.want {
			t.Fatalf("rpcError(%v) = %v, want %v", test.err, got, test.want)
		}
	}
}

func TestReasonError(t *testing.T) {
	err := reasonError(codes.PermissionDenied, "banned", reasonAccountBanned)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v", status.Code(err))
	}
	if !containsReason(err, reasonAccountBanned) {
		t.Fatalf("error does not carry the reason: %v", err)
	}
}

func containsReason(err error, reason string) bool {
	st := status.Convert(err)
	for _, detail := range st.Details() {
		if info, ok := detail.(interface{ GetReason() string }); ok && info.GetReason() == reason {
			return true
		}
	}
	return false
}
