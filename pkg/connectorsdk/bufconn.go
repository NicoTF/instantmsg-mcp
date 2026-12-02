package connectorsdk

import (
	"context"
	"fmt"
	"net"
	"sync"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

const bufconnBufferSize = 1024 * 1024

// DialInProcess starts impl on an in-memory gRPC listener and returns a client
// connection to it. The returned stop function is idempotent and must be called
// to release the server and listener.
func DialInProcess(_ context.Context, impl connectorv1.ConnectorServiceServer, opts ...grpc.ServerOption) (*grpc.ClientConn, func(), error) {
	listener := bufconn.Listen(bufconnBufferSize)
	server := NewServer(opts...)
	Register(server, impl)

	go func() {
		_ = server.Serve(listener)
	}()

	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(MaxMessageBytes),
			grpc.MaxCallRecvMsgSize(MaxMessageBytes),
		),
	)
	if err != nil {
		server.Stop()
		_ = listener.Close()
		return nil, nil, fmt.Errorf("dial in-process connector: %w", err)
	}

	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = conn.Close()
			server.Stop()
			_ = listener.Close()
		})
	}
	return conn, stop, nil
}
