// Package migrations embeds the SQL migrations applied by the msgmcp binary.
package migrations

import "embed"

// FS holds the goose migration files.
//
//go:embed *.sql
var FS embed.FS
