package connectorsdk

import (
	"context"
	"net"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// Register registers a connector implementation on a gRPC server.
func Register(server grpc.ServiceRegistrar, impl connectorv1.ConnectorServiceServer) {
	connectorv1.RegisterConnectorServiceServer(server, impl)
}

// NewServer creates a gRPC server for serving a connector implementation.
func NewServer(opts ...grpc.ServerOption) *grpc.Server {
	opts = append(opts,
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.MaxRecvMsgSize(MaxMessageBytes),
		grpc.MaxSendMsgSize(MaxMessageBytes),
	)
	return grpc.NewServer(opts...)
}

// Serve registers impl and serves until ctx is canceled, then stops gracefully.
func Serve(ctx context.Context, listener net.Listener, impl connectorv1.ConnectorServiceServer, opts ...grpc.ServerOption) error {
	server := NewServer(opts...)
	Register(server, impl)

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	select {
	case <-ctx.Done():
		server.GracefulStop()
		return nil
	case err := <-serveErr:
		return err
	}
}
