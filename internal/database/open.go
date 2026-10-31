// Package database owns the SQLite connection, the versioned forward-only
// migrations, and the transaction boundary used by the rest of the backend.
//
// Transaction discipline (architecture section 4.1): a write transaction stays
// short and must never span a gRPC call, a filesystem validation, a systemd
// operation, or a health check. Callers perform external work first and open
// the transaction only to persist the resulting state.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	// Registers the "sqlite3" driver.
	_ "github.com/mattn/go-sqlite3"
)

const (
	// DefaultBusyTimeoutMS is the SQLite busy timeout required by the
	// reviewed architecture.
	DefaultBusyTimeoutMS = 5000

	// DefaultMaxOpenConns bounds the Phase 1 connection pool. SQLite allows a
	// single writer; the write lock is taken by BEGIN IMMEDIATE and the busy
	// timeout resolves contention, so a small pool stays safe.
	DefaultMaxOpenConns = 4

	// DefaultMaxIdleConns keeps the pool warm for short reads.
	DefaultMaxIdleConns = 4

	// DefaultConnMaxLifetime recycles connections so that a long-lived
	// process cannot pin stale file handles.
	DefaultConnMaxLifetime = 30 * time.Minute
)

// Config describes how the SQLite database is opened.
type Config struct {
	// Path is the SQLite database file path.
	Path string
	// MaxOpenConns bounds the size of the connection pool.
	MaxOpenConns int
	// MaxIdleConns bounds the number of idle pooled connections.
	MaxIdleConns int
	// ConnMaxLifetime recycles connections after this duration.
	ConnMaxLifetime time.Duration
	// BusyTimeoutMS is the SQLite busy timeout in milliseconds.
	BusyTimeoutMS int
}

// DefaultConfig builds the reviewed connection configuration for a database
// file. The caller supplies the path; the database package never depends on
// the process configuration package.
func DefaultConfig(path string) Config {
	return Config{
		Path:            path,
		MaxOpenConns:    DefaultMaxOpenConns,
		MaxIdleConns:    DefaultMaxIdleConns,
		ConnMaxLifetime: DefaultConnMaxLifetime,
		BusyTimeoutMS:   DefaultBusyTimeoutMS,
	}
}

// buildDSN renders the driver connection string. Every pragma required by the
// reviewed architecture is applied to each new connection by the driver.
func buildDSN(cfg Config) string {
	u := &url.URL{Scheme: "file", Path: cfg.Path}
	q := u.Query()
	q.Set("_foreign_keys", "on")
	q.Set("_journal_mode", "WAL")
	q.Set("_synchronous", "FULL")
	q.Set("_busy_timeout", fmt.Sprintf("%d", cfg.BusyTimeoutMS))
	// Transactions are opened with BEGIN IMMEDIATE so the write lock is taken
	// up front instead of being upgraded mid-transaction.
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	return u.String()
}

// Open opens the SQLite database with the required pragmas and pool limits.
// It fails closed: if a required pragma is not in effect, the database handle
// is closed and an error is returned rather than continuing unsafely.
func Open(cfg Config) (*sql.DB, error) {
	return OpenContext(context.Background(), cfg)
}

// OpenContext is Open with a caller-supplied context for the initial
// connection handshake.
func OpenContext(ctx context.Context, cfg Config) (*sql.DB, error) {
	if strings.TrimSpace(cfg.Path) == "" {
		return nil, errors.New("database: config path is required")
	}
	cfg = cfg.withDefaults()

	dir := filepath.Dir(cfg.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("database: create data directory %s: %w", dir, err)
	}

	db, err := sql.Open("sqlite3", buildDSN(cfg))
	if err != nil {
		return nil, fmt.Errorf("database: open %s: %w", cfg.Path, err)
	}
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("database: ping %s: %w", cfg.Path, err)
	}
	if err := verifyPragmas(ctx, db, cfg); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// withDefaults fills unset values with the reviewed defaults.
func (c Config) withDefaults() Config {
	if c.MaxOpenConns <= 0 {
		c.MaxOpenConns = DefaultMaxOpenConns
	}
	if c.MaxIdleConns < 0 {
		c.MaxIdleConns = 0
	}
	if c.MaxIdleConns > c.MaxOpenConns {
		c.MaxIdleConns = c.MaxOpenConns
	}
	if c.ConnMaxLifetime <= 0 {
		c.ConnMaxLifetime = DefaultConnMaxLifetime
	}
	if c.BusyTimeoutMS <= 0 {
		c.BusyTimeoutMS = DefaultBusyTimeoutMS
	}
	return c
}

// verifyPragmas confirms that the required pragmas are actually in effect.
// A pragma that merely parses is not proof that the control works.
func verifyPragmas(ctx context.Context, db *sql.DB, cfg Config) error {
	var foreignKeys int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return fmt.Errorf("database: read foreign_keys pragma: %w", err)
	}
	if foreignKeys != 1 {
		return fmt.Errorf("database: foreign_keys pragma is not enabled (got %d)", foreignKeys)
	}

	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		return fmt.Errorf("database: read journal_mode pragma: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return fmt.Errorf("database: journal_mode is %q, want wal", journalMode)
	}

	var synchronous int
	if err := db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
		return fmt.Errorf("database: read synchronous pragma: %w", err)
	}
	// SQLite reports 0=OFF, 1=NORMAL, 2=FULL.
	if synchronous != 2 {
		return fmt.Errorf("database: synchronous is %d, want 2 (FULL)", synchronous)
	}

	var busyTimeout int
	if err := db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return fmt.Errorf("database: read busy_timeout pragma: %w", err)
	}
	if busyTimeout != cfg.BusyTimeoutMS {
		return fmt.Errorf("database: busy_timeout is %d, want %d", busyTimeout, cfg.BusyTimeoutMS)
	}
	return nil
}
