package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/gateway"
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

	server := gateway.New(gateway.Config{
		Listen:          cfg.Gateway.Listen,
		PublicURL:       cfg.Gateway.PublicURL,
		ShutdownTimeout: cfg.Gateway.Shutdown,
	}, logger, pool)

	if err := server.Run(ctx); err != nil {
		logger.Error("gateway stopped with error", "error", err)
		return 1
	}
	logger.Info("gateway stopped")
	return 0
}
