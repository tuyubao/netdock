// Package migrations embeds the versioned, forward-only NetDock SQL
// migrations. The database package applies them in order and records each
// applied version in schema_migrations.
package migrations

import "embed"

// FS holds every *.sql migration file in this directory. File names follow
// the pattern <version>_<name>.sql, for example 0001_phase1.sql.
//
//go:embed *.sql
var FS embed.FS
