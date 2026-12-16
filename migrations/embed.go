// Package migrations contains the game server's ordered SQL migrations.
package migrations

import "embed"

// FS excludes the current schema.sql snapshot used by sqlc and test fixtures.
//
//go:embed *.up.sql
var FS embed.FS
