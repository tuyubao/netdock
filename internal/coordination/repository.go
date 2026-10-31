package coordination

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/mattn/go-sqlite3"

	"netdock/internal/database"
)

// dbNowMS is the database clock in UTC Unix milliseconds. Every lease
// decision (acquisition, expiry comparison, renewal bound) is made against
// this single clock, never against the process clock, so a drifted host or a
// paused process cannot misjudge expiry.
const dbNowMS = "CAST(unixepoch('subsec')*1000 AS INTEGER)"

// leaseRepo is the SQLite persistence layer of the coordinator. Every method
// runs inside a caller-provided transaction and every method maps SQLite
// busy and foreign-key failures to coordination errors.
type leaseRepo struct {
	db *sql.DB
}

// leaseState is the persisted node_mutation_leases row. An empty OwnerKind
// means the row is free; the fencing token is kept even on a free row.
type leaseState struct {
	NodeID     string
	OwnerKind  string
	OwnerID    string
	Token      int64
	AcquiredMs int64
	ExpiresMs  int64
}

// busyMapped translates the SQLite failures the coordinator can act on. Busy
// and locked errors become ErrBusy, foreign-key failures on the lease row
// become ErrNodeNotFound, everything else passes through untouched.
func busyMapped(op string, err error) error {
	if err == nil {
		return nil
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		if sqliteErr.Code == sqlite3.ErrBusy || sqliteErr.Code == sqlite3.ErrLocked {
			return newError(ErrBusy, op, "database is busy")
		}
		if sqliteErr.ExtendedCode == sqlite3.ErrConstraintForeignKey {
			return newError(ErrNodeNotFound, op, "node row is missing")
		}
	}
	return err
}

// nodeExists reports whether the node row the lease references is present.
func (r *leaseRepo) nodeExists(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM nodes WHERE id = ?`, nodeID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, busyMapped("nodeExists", err)
	}
	return true, nil
}

// ensureRow creates the lease row in the free state if the node has never
// been leased before. The row is kept forever: release clears the owner
// fields, the fencing token never resets.
func (r *leaseRepo) ensureRow(ctx context.Context, tx *sql.Tx, nodeID string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO node_mutation_leases (node_id, fencing_token)
		VALUES (?, 0)
		ON CONFLICT(node_id) DO NOTHING`, nodeID)
	return busyMapped("ensureRow", err)
}

// takeover conditionally claims a free or expired row. It returns false
// without modifying anything when a live owner holds the lease. A successful
// takeover increments the fencing token, so every previous owner's token is
// stale from that moment on.
func (r *leaseRepo) takeover(ctx context.Context, tx *sql.Tx, nodeID string, kind OwnerKind, ownerID string, ttl time.Duration) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE node_mutation_leases
		SET owner_kind = ?, owner_id = ?,
		    fencing_token = fencing_token + 1,
		    acquired_at_ms = (`+dbNowMS+`),
		    lease_expires_at_ms = (`+dbNowMS+`) + ?
		WHERE node_id = ?
		  AND (owner_kind IS NULL OR lease_expires_at_ms <= (`+dbNowMS+`))`,
		kind, ownerID, ttl.Milliseconds(), nodeID)
	if err != nil {
		return false, busyMapped("takeover", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, busyMapped("takeover", err)
	}
	return n == 1, nil
}

// replaceOwner performs the fenced half of a proven-dead process takeover.
// Matching every old identity field makes the liveness observation a CAS:
// if the lease changed after it was read, no replacement occurs.
func (r *leaseRepo) replaceOwner(ctx context.Context, tx *sql.Tx, old leaseState, kind OwnerKind, ownerID string, ttl time.Duration) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE node_mutation_leases
		SET owner_kind = ?, owner_id = ?, fencing_token = fencing_token + 1,
		    acquired_at_ms = (`+dbNowMS+`), lease_expires_at_ms = (`+dbNowMS+`) + ?
		WHERE node_id = ? AND owner_kind = ? AND owner_id = ? AND fencing_token = ?`,
		kind, ownerID, ttl.Milliseconds(), old.NodeID, old.OwnerKind, old.OwnerID, old.Token)
	if err != nil {
		return false, busyMapped("replace owner", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, busyMapped("replace owner", err)
	}
	return n == 1, nil
}

// renew extends a live, still-owned lease to now+ttl. It returns false when
// the row no longer carries the caller's token and owner or when the lease
// has already expired: an expired lease can only be recovered by acquiring
// again, never by renewal.
func (r *leaseRepo) renew(ctx context.Context, tx *sql.Tx, nodeID, ownerID string, kind OwnerKind, token int64, ttl time.Duration) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE node_mutation_leases
		SET lease_expires_at_ms = (`+dbNowMS+`) + ?
		WHERE node_id = ? AND owner_kind = ? AND owner_id = ? AND fencing_token = ?
		  AND lease_expires_at_ms > (`+dbNowMS+`)`,
		ttl.Milliseconds(), nodeID, kind, ownerID, token)
	if err != nil {
		return false, busyMapped("renew", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, busyMapped("renew", err)
	}
	return n == 1, nil
}

// release frees a lease that is still owned by the caller's token. The
// fencing token is kept, so the next acquisition is strictly higher. It
// returns false when the token or the owner no longer matches, which is how
// a stale owner is prevented from freeing its successor's lease.
func (r *leaseRepo) release(ctx context.Context, tx *sql.Tx, nodeID, ownerID string, kind OwnerKind, token int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE node_mutation_leases
		SET owner_kind = NULL, owner_id = NULL,
		    acquired_at_ms = NULL, lease_expires_at_ms = NULL
		WHERE node_id = ? AND owner_kind = ? AND owner_id = ? AND fencing_token = ?`,
		nodeID, kind, ownerID, token)
	if err != nil {
		return false, busyMapped("release", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, busyMapped("release", err)
	}
	return n == 1, nil
}

// read loads the persisted row. A missing row is an abnormal state: the
// coordinator creates the row before any lease operation, so it can only
// disappear through a node deletion.
func (r *leaseRepo) read(ctx context.Context, tx *sql.Tx, nodeID string) (leaseState, error) {
	var s leaseState
	var ownerKind, ownerID sql.NullString
	var acquired, expires sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT owner_kind, owner_id, fencing_token, acquired_at_ms, lease_expires_at_ms
		FROM node_mutation_leases WHERE node_id = ?`, nodeID).Scan(
		&ownerKind, &ownerID, &s.Token, &acquired, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return s, newError(ErrAbnormalState, "read", "lease row for %q is missing", nodeID)
	}
	if err != nil {
		return s, busyMapped("read", err)
	}
	s.NodeID = nodeID
	if ownerKind.Valid {
		s.OwnerKind = ownerKind.String
	}
	if ownerID.Valid {
		s.OwnerID = ownerID.String
	}
	if acquired.Valid {
		s.AcquiredMs = acquired.Int64
	}
	if expires.Valid {
		s.ExpiresMs = expires.Int64
	}
	return s, nil
}

// now reads the database clock.
func (r *leaseRepo) now(ctx context.Context, tx *sql.Tx) (int64, error) {
	var now int64
	if err := tx.QueryRowContext(ctx, `SELECT `+dbNowMS).Scan(&now); err != nil {
		return 0, busyMapped("now", err)
	}
	return now, nil
}

// generation reads the node's current desired generation, the value every
// side-effect CAS must agree with.
func (r *leaseRepo) generation(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	var generation int64
	err := tx.QueryRowContext(ctx,
		`SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, newError(ErrNodeNotFound, "generation", "node %q is missing", nodeID)
	}
	if err != nil {
		return 0, busyMapped("generation", err)
	}
	return generation, nil
}

// withLeaseTx runs fn inside a short IMMEDIATE write transaction and maps
// busy failures from the BEGIN itself to ErrBusy.
func (r *leaseRepo) withLeaseTx(ctx context.Context, fn func(*sql.Tx) error) error {
	err := database.WithImmediateTx(ctx, r.db, fn)
	if err == nil {
		return nil
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && (sqliteErr.Code == sqlite3.ErrBusy || sqliteErr.Code == sqlite3.ErrLocked) {
		return newError(ErrBusy, "withLeaseTx", "database is busy")
	}
	return err
}
