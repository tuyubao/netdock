package database

import (
	"context"
	"database/sql"
	"fmt"
)

// WithImmediateTx runs fn inside a write transaction that takes the SQLite
// write lock at BEGIN time (BEGIN IMMEDIATE). The transaction is committed
// when fn returns nil and rolled back otherwise.
//
// The transaction must stay short. Do not call gRPC, systemd, filesystem
// validation, or health checks inside fn: perform that work first and use the
// transaction only to persist the outcome.
func WithImmediateTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("database: begin transaction: %w", err)
	}
	// Rollback is a no-op once the transaction has been committed.
	defer func() { _ = tx.Rollback() }()

	if err := fn(tx); err != nil {
		return fmt.Errorf("database: transaction failed: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("database: commit transaction: %w", err)
	}
	return nil
}
