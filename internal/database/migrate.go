package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"time"

	"netdock/migrations"
)

// migrationNamePattern parses migration file names of the form
// <version>_<name>.sql, for example 0001_phase1.sql.
var migrationNamePattern = regexp.MustCompile(`^(\d+)_([A-Za-z0-9_]+)\.sql$`)

// migration is a single versioned, forward-only schema migration.
type migration struct {
	Version int
	Name    string
	SQL     string
}

// MigrateFS applies the migrations in fsys to db. The Agent uses its own
// embedded, versioned migration set with the same forward-only semantics.
func MigrateFS(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	return migrateFromFS(ctx, db, fsys)
}

// Migrate applies every pending migration in version order. It is forward
// only: applied migrations are never downgraded or re-applied, and a database
// carrying a schema version unknown to this build refuses to start.
func Migrate(ctx context.Context, db *sql.DB) error {
	return migrateFromFS(ctx, db, embeddedMigrations())
}

// embeddedMigrations returns the compiled-in migration files.
func embeddedMigrations() fs.FS { return migrations.FS }

// migrateFromFS applies the migrations found in fsys. It is the testable
// core of Migrate.
func migrateFromFS(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	if err := ensureMigrationsTable(ctx, db); err != nil {
		return err
	}
	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return err
	}
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	if len(migrations) == 0 {
		return errors.New("database: no migration files found")
	}

	latestKnown := migrations[len(migrations)-1].Version
	for _, version := range applied.sortedVersions() {
		if version > latestKnown {
			return fmt.Errorf("database: database schema version %d is newer than the newest known migration %d", version, latestKnown)
		}
	}

	for _, m := range migrations {
		if applied[m.Version] {
			continue
		}
		if err := applyMigration(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

// ensureMigrationsTable creates the bookkeeping table if it does not exist.
func ensureMigrationsTable(ctx context.Context, db *sql.DB) error {
	const ddl = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version         INTEGER PRIMARY KEY,
    applied_at_ms   INTEGER NOT NULL
)`
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("database: create schema_migrations: %w", err)
	}
	return nil
}

// appliedVersions reads the set of already applied migration versions.
func appliedVersions(ctx context.Context, db *sql.DB) (versionSet, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("database: read schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := versionSet{}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("database: scan schema_migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("database: read schema_migrations: %w", err)
	}
	return applied, nil
}

// loadMigrations reads and validates every SQL migration file in fsys.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("database: read migrations: %w", err)
	}
	var out []migration
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationNamePattern.FindStringSubmatch(entry.Name())
		if match == nil {
			// Not a migration file (for example a README); ignore it.
			continue
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("database: invalid migration version in %s: %w", entry.Name(), err)
		}
		content, err := fs.ReadFile(fsys, path.Join(".", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("database: read migration %s: %w", entry.Name(), err)
		}
		out = append(out, migration{Version: version, Name: match[2], SQL: string(content)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })

	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("database: duplicate migration version %d", out[i].Version)
		}
	}
	return out, nil
}

// applyMigration runs one migration inside a single transaction together with
// the bookkeeping insert. A failure rolls back the whole migration, leaving
// neither partial schema nor a version record.
//
// The version is re-checked inside the transaction. The initial scan happens
// outside any transaction, so two starters that begin at the same time can
// both believe the migration is pending; BEGIN IMMEDIATE serializes them, and
// the second one observes the version record written by the first one and
// skips the migration instead of failing on duplicated DDL.
func applyMigration(ctx context.Context, db *sql.DB, m migration) error {
	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		var applied int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.Version).Scan(&applied); err != nil {
			return fmt.Errorf("check migration version: %w", err)
		}
		if applied > 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("execute migration SQL: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at_ms) VALUES (?, ?)`,
			m.Version, time.Now().UnixMilli()); err != nil {
			return fmt.Errorf("record migration version: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("database: apply migration %04d_%s: %w", m.Version, m.Name, err)
	}
	return nil
}

// versionSet is a small helper for deterministic error messages.
type versionSet map[int]bool

func (v versionSet) sortedVersions() []int {
	out := make([]int, 0, len(v))
	for version := range v {
		out = append(out, version)
	}
	sort.Ints(out)
	return out
}
