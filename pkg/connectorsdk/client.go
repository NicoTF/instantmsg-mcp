// Package connectorsdk provides shared helpers for implementing and calling
// connector.v1 services. It is the stable public Go surface between the
// gateway and connector processes.
package connectorsdk

import (
	"context"
	"fmt"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// MaxMessageBytes accommodates inline media uploads. The gRPC default of 4 MiB
// is far too small for a send_media payload.
const MaxMessageBytes = 64 << 20

// NewClient wraps a gRPC connection as a ConnectorService client.
func NewClient(conn grpc.ClientConnInterface) connectorv1.ConnectorServiceClient {
	return connectorv1.NewConnectorServiceClient(conn)
}

// Dial creates a client connection to a remote connector. When no dial options
// are supplied it uses plaintext transport, matching the isolated compose
// network used in v1.
func Dial(_ context.Context, target string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	if len(opts) == 0 {
		opts = []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	}
	opts = append(opts,
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(MaxMessageBytes),
			grpc.MaxCallRecvMsgSize(MaxMessageBytes),
		),
	)
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial connector %q: %w", target, err)
	}
	return conn, nil
}
