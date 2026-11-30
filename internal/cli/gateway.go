package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/config"
	"github.com/NicoTF/instantmsg-mcp/internal/connector"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/gateway"
	"github.com/NicoTF/instantmsg-mcp/pkg/connectorsdk"
)

func runGateway(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("gateway", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp: %v\n", err)
		return 1
	}

	pool, err := db.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns)
	if err != nil {
		logger.Error("open database", "error", err)
		return 1
	}
	defer pool.Close()

	runtime, err := newConnectorRuntime(ctx, cfg, logger)
	if err != nil {
		logger.Error("start connectors", "error", err)
		return 1
	}
	defer runtime.close()

	server := gateway.New(gateway.Config{
		Listen:          cfg.Gateway.Listen,
		PublicURL:       cfg.Gateway.PublicURL,
		ShutdownTimeout: cfg.Gateway.Shutdown,
	}, logger, gateway.Dependencies{
		Pinger:     pool,
		Connectors: runtime.registry,
		Tokens:     auth.NewStore(pool),
	})

	if err := server.Run(ctx); err != nil {
		logger.Error("gateway stopped with error", "error", err)
		return 1
	}
	logger.Info("gateway stopped")
	return 0
}

type connectorRuntime struct {
	registry *connector.Registry
	close    func()
}

func newConnectorRuntime(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*connectorRuntime, error) {
	entries := make([]connector.Entry, 0, len(cfg.Gateway.Connectors)+1)
	closers := make([]func(), 0, len(cfg.Gateway.Connectors)+1)
	closeAll := func() {
		for _, closer := range closers {
			closer()
		}
	}

	for _, endpoint := range cfg.Gateway.Connectors {
		connection, err := connectorsdk.Dial(ctx, endpoint.Address)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("dial connector %s: %w", endpoint.AccountID, err)
		}
		closers = append(closers, func() { _ = connection.Close() })
		entries = append(entries, connector.Entry{
			AccountID: endpoint.AccountID,
			Client:    connectorsdk.NewClient(connection),
		})
		logger.Info("registered remote connector", "account_id", endpoint.AccountID, "address", endpoint.Address)
	}

	if cfg.Gateway.FakeConnector {
		connection, stop, err := connectorsdk.DialInProcess(ctx, fake.New())
		if err != nil {
			closeAll()
			return nil, err
		}
		closers = append(closers, stop)
		entries = append(entries, connector.Entry{
			AccountID: fake.AccountID,
			Client:    connectorsdk.NewClient(connection),
		})
		logger.Warn("fake connector enabled: serving deterministic demo data (development only)")
	}

	registry, err := connector.NewRegistry(entries...)
	if err != nil {
		closeAll()
		return nil, err
	}
	return &connectorRuntime{registry: registry, close: closeAll}, nil
}
