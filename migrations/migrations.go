// Package migrations embeds the versioned SQL migration files applied by
// internal/db at startup.
//
// This package lives beside the .sql files because go:embed patterns may
// not contain "..": a package under internal/ cannot embed migrations at
// the repository root.
package migrations

import "embed"

// FS holds the embedded migration files (NNNN_name.sql), rooted here.
//
//go:embed *.sql
var FS embed.FS
