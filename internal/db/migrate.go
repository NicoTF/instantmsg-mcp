package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/NicoTF/instantmsg-mcp/internal/db/migrations"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the pgx database/sql driver used by goose
	"github.com/pressly/goose/v3"
)

// Migrate applies all pending migrations.
func Migrate(ctx context.Context, databaseURL string, logger *slog.Logger) error {
	return runMigrations(ctx, databaseURL, logger, true)
}

// MigrateDown rolls back all applied migrations. It exists for development and
// tests; the msgmcp CLI only exposes the forward direction.
func MigrateDown(ctx context.Context, databaseURL string, logger *slog.Logger) error {
	return runMigrations(ctx, databaseURL, logger, false)
}

func runMigrations(ctx context.Context, databaseURL string, logger *slog.Logger, up bool) error {
	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()

	if err := sqlDB.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	options := []goose.ProviderOption{goose.WithVerbose(false)}
	if logger != nil {
		options = append(options, goose.WithSlog(logger))
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS, options...)
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}

	direction := "up"
	var results []*goose.MigrationResult
	if up {
		results, err = provider.Up(ctx)
	} else {
		direction = "down"
		results, err = provider.DownTo(ctx, 0)
	}
	if err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}

	if logger != nil {
		if len(results) == 0 {
			logger.Info("database schema up to date")
		} else {
			versions := make([]int64, 0, len(results))
			for _, result := range results {
				if result.Source != nil {
					versions = append(versions, result.Source.Version)
				}
			}
			logger.Info("database migrations applied", "direction", direction, "count", len(results), "versions", versions)
		}
	}
	return nil
}
