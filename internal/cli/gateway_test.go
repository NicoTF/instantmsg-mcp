package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"

	"google.golang.org/grpc"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

func TestNewConnectorRuntimeRemote(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := grpc.NewServer()
	connectorsdk.Register(server, fake.New())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	cfg := &config.Config{Gateway: config.Gateway{Connectors: []config.ConnectorEndpoint{{
		AccountID: fake.AccountID,
		Address:   listener.Addr().String(),
	}}}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime, err := newConnectorRuntime(context.Background(), cfg, logger)
	if err != nil {
		t.Fatalf("newConnectorRuntime: %v", err)
	}
	t.Cleanup(runtime.close)

	entry, ok := runtime.registry.Lookup(fake.AccountID)
	if !ok {
		t.Fatal("remote connector was not registered")
	}
	response, err := entry.Client.Describe(context.Background(), &connectorv1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if response.GetAccount().GetConnector() != "whatsapp" {
		t.Fatalf("account = %+v", response.GetAccount())
	}
}
