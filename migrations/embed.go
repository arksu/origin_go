// Package migrations contains the game server's ordered SQL migrations.
package migrations

import "embed"

// FS contains the same up migrations that sqlc reads at build time.
//
//go:embed *.up.sql
var FS embed.FS
