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
	if !cfg.Gateway.FakeConnector {
		registry, err := connector.NewRegistry()
		if err != nil {
			return nil, err
		}
		return &connectorRuntime{registry: registry, close: func() {}}, nil
	}

	connection, stop, err := connectorsdk.DialInProcess(ctx, fake.New())
	if err != nil {
		return nil, err
	}
	registry, err := connector.NewRegistry(connector.Entry{
		AccountID: fake.AccountID,
		Client:    connectorsdk.NewClient(connection),
	})
	if err != nil {
		stop()
		return nil, err
	}
	logger.Warn("fake connector enabled: serving deterministic demo data (development only)")
	return &connectorRuntime{registry: registry, close: stop}, nil
}
