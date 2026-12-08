// Package migrations embeds the SQL migration files so the API binary can apply
// them on startup without needing the files on disk.
package migrations

import "embed"

// FS holds every golang-migrate file (NNNNNN_name.up.sql / .down.sql) in this directory.
//
//go:embed *.sql
var FS embed.FS
