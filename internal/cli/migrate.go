package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/NicoTF/instantmsg-mcp/internal/db"
)

func runMigrate(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("migrate", stderr)
	configPath := fs.String("config", "", "path to a YAML configuration file")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	cfg, logger, err := loadRuntime(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "msgmcp: %v\n", err)
		return 1
	}

	if err := db.Migrate(ctx, cfg.Database.URL, logger); err != nil {
		logger.Error("database migration failed", "error", err)
		return 1
	}
	return 0
}
