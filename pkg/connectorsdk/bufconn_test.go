package connectorsdk

import (
	"context"
	"testing"
	"time"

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
