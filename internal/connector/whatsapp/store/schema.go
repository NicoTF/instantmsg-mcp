package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// EnsureSchema creates the whatsmeow schema when it does not exist. The schema
// name is validated before being quoted as a SQL identifier.
func EnsureSchema(ctx context.Context, dsn, schema string) error {
	if !validSchemaName(schema) {
		return fmt.Errorf("invalid schema name %q", schema)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect for schema setup: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS "`+schema+`"`); err != nil {
		return fmt.Errorf("create schema %s: %w", schema, err)
	}
	return nil
}

// validSchemaName matches the lowercase identifier subset accepted by config.
func validSchemaName(schema string) bool {
	if len(schema) == 0 || len(schema) > 63 {
		return false
	}
	for i, char := range schema {
		switch {
		case char >= 'a' && char <= 'z':
		case char >= '0' && char <= '9' && i > 0:
		case char == '_' && i > 0:
		default:
			return false
		}
	}
	return true
}
