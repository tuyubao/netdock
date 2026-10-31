package coordination_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/database"
)

// testDB opens a real file-backed SQLite database with the reviewed pragmas
// and the full Phase 1 schema. A file path is required: several tests use
// more than one connection, which an in-memory database cannot share.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(database.Config{
		Path:          dir + "/netdock.db",
		MaxOpenConns:  4,
		MaxIdleConns:  4,
		BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	return db
}

// insertNode creates the node row the lease table references. The
// coordinator never creates nodes itself; node lifecycle belongs to other
// tasks.
func insertNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'STOPPED', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

// backdate makes the held lease expired by moving both timestamps ten minutes
// into the past. It keeps the row's CHECK invariant (expires > acquired).
func backdate(t *testing.T, db *sql.DB, nodeID string) {
	t.Helper()
	res, err := db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id = ?`, nodeID)
	if err != nil {
		t.Fatalf("backdate lease: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("backdate lease affected %d rows (err %v), want 1", n, err)
	}
}

type leaseRow struct {
	OwnerKind string
	OwnerID   sql.NullString
	Token     int64
	Acquired  sql.NullInt64
	Expires   sql.NullInt64
}

func readLease(t *testing.T, db *sql.DB, nodeID string) leaseRow {
	t.Helper()
	var row leaseRow
	var ownerKind sql.NullString
	err := db.QueryRow(`SELECT owner_kind, owner_id, fencing_token,
		acquired_at_ms, lease_expires_at_ms
		FROM node_mutation_leases WHERE node_id = ?`, nodeID).Scan(
		&ownerKind, &row.OwnerID, &row.Token, &row.Acquired, &row.Expires)
	if err != nil {
		t.Fatalf("read lease row: %v", err)
	}
	if ownerKind.Valid {
		row.OwnerKind = ownerKind.String
	}
	return row
}

// dbNow reads the database clock in UTC Unix milliseconds. Lease expiry is
// decided by the database clock, so tests compare against it too.
func dbNow(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var now int64
	if err := db.QueryRow(
		`SELECT CAST(unixepoch('subsec')*1000 AS INTEGER)`).Scan(&now); err != nil {
		t.Fatalf("read database clock: %v", err)
	}
	return now
}

func acquire(t *testing.T, coord *coordination.Coordinator, ownerID string) (*coordination.Lease, error) {
	t.Helper()
	return coord.Acquire(context.Background(), "node-1",
		coordination.OwnerUserOperation, ownerID, time.Minute)
}

func TestAcquireReturnsAMonotonicTokenOnFirstAcquisition(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if lease.FencingToken != 1 {
		t.Fatalf("FencingToken = %d, want 1 on first acquisition", lease.FencingToken)
	}
	if lease.NodeID != "node-1" || lease.OwnerID != "op-1" {
		t.Fatalf("lease = %+v, want node-1/op-1", lease)
	}

	row := readLease(t, db, "node-1")
	if row.OwnerKind != string(coordination.OwnerUserOperation) || !row.OwnerID.Valid || row.OwnerID.String != "op-1" {
		t.Fatalf("persisted owner = %q/%v, want USER_OPERATION/op-1", row.OwnerKind, row.OwnerID)
	}
	if row.Token != 1 {
		t.Fatalf("persisted token = %d, want 1", row.Token)
	}
	if !row.Acquired.Valid || !row.Expires.Valid {
		t.Fatalf("persisted timestamps are missing: %+v", row)
	}
	now := dbNow(t, db)
	if row.Expires.Int64 <= now || row.Expires.Int64 > now+60_000 {
		t.Fatalf("expires = %d, now = %d, want within the 60s TTL", row.Expires.Int64, now)
	}
	if row.Expires.Int64 <= row.Acquired.Int64 {
		t.Fatalf("expires %d not after acquired %d", row.Expires.Int64, row.Acquired.Int64)
	}
}

func TestAcquireRejectsAConcurrentLiveHolder(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	if _, err := acquire(t, coord, "op-1"); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	_, err := acquire(t, coord, "op-2")
	if !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("second Acquire error = %v, want %v", err, coordination.ErrLeaseHeld)
	}
	if !strings.Contains(err.Error(), "op-1") {
		t.Fatalf("error %q does not identify the current holder", err)
	}
	if row := readLease(t, db, "node-1"); row.Token != 1 {
		t.Fatalf("a rejected acquisition bumped the token to %d, want 1", row.Token)
	}
}

func TestAcquireTakesOverAnExpiredLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	first, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")

	second, err := acquire(t, coord, "op-2")
	if err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}
	if second.FencingToken != first.FencingToken+1 {
		t.Fatalf("takeover token = %d, want %d", second.FencingToken, first.FencingToken+1)
	}
	if row := readLease(t, db, "node-1"); row.Token != 2 || row.OwnerID.String != "op-2" {
		t.Fatalf("row after takeover = %+v, want token 2 owned by op-2", row)
	}

	// The stale owner must not be able to renew, release, or assert anything.
	if err := first.Renew(context.Background(), time.Minute); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale Renew error = %v, want %v", err, coordination.ErrLeaseLost)
	}
}

func TestRenewExtendsTheExpiryWithinTheBound(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := lease.Renew(context.Background(), 30*time.Second); err != nil {
		t.Fatalf("Renew: %v", err)
	}

	row := readLease(t, db, "node-1")
	now := dbNow(t, db)
	if row.Token != 1 {
		t.Fatalf("renewal changed the token to %d, want 1", row.Token)
	}
	if row.Expires.Int64 <= now+29_000 || row.Expires.Int64 > now+31_000 {
		t.Fatalf("expires = %d, now = %d, want a 30s bound from now", row.Expires.Int64, now)
	}
}

func TestRenewRejectsAnExpiredLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")

	if err := lease.Renew(context.Background(), time.Minute); !errors.Is(err, coordination.ErrLeaseExpired) {
		t.Fatalf("Renew error = %v, want %v", err, coordination.ErrLeaseExpired)
	}
	// The expired lease is still owned by op-1: renewal failed, it did not
	// change the row.
	if row := readLease(t, db, "node-1"); row.OwnerID.String != "op-1" || row.Token != 1 {
		t.Fatalf("row after rejected renewal = %+v, want op-1 with token 1", row)
	}
}

func TestReleaseFreesTheLeaseButKeepsTheToken(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := lease.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}

	row := readLease(t, db, "node-1")
	if row.OwnerKind != "" || row.OwnerID.Valid || row.Acquired.Valid || row.Expires.Valid {
		t.Fatalf("released row = %+v, want a free row", row)
	}
	if row.Token != 1 {
		t.Fatalf("release reset the token to %d, want 1 (tokens never reset)", row.Token)
	}

	// The next holder gets a strictly higher token.
	second, err := acquire(t, coord, "op-2")
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if second.FencingToken != 2 {
		t.Fatalf("token after release and re-acquire = %d, want 2", second.FencingToken)
	}
}

func TestAcquireAfterProcessExitReplacesOnlyAProvenDeadOwner(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	aliveOwner, err := coordination.NewProcessOwnerID("alive")
	if err != nil {
		t.Fatalf("NewProcessOwnerID: %v", err)
	}
	first, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, aliveOwner, time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	newOwner, err := coordination.NewProcessOwnerID("replacement")
	if err != nil {
		t.Fatalf("NewProcessOwnerID: %v", err)
	}
	if _, err := coord.AcquireAfterProcessExit(context.Background(), "node-1", coordination.OwnerDeployment, newOwner, time.Minute); !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("live owner takeover error = %v, want ErrLeaseHeld", err)
	}

	parts := strings.Split(aliveOwner, ":")
	parts[3] = "2147483647"
	deadOwner := strings.Join(parts, ":")
	if _, err := db.Exec(`UPDATE node_mutation_leases SET owner_id = ? WHERE node_id = ?`, deadOwner, "node-1"); err != nil {
		t.Fatalf("replace fixture owner: %v", err)
	}
	taken, err := coord.AcquireAfterProcessExit(context.Background(), "node-1", coordination.OwnerDeployment, newOwner, time.Minute)
	if err != nil {
		t.Fatalf("dead owner takeover: %v", err)
	}
	if taken.FencingToken != first.FencingToken+1 {
		t.Fatalf("takeover token = %d, want %d", taken.FencingToken, first.FencingToken+1)
	}
}

func TestAcquireAfterProcessExitLeavesLegacyOwnerProtected(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)
	if _, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "legacy-owner", time.Minute); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	newOwner, err := coordination.NewProcessOwnerID("replacement")
	if err != nil {
		t.Fatalf("NewProcessOwnerID: %v", err)
	}
	if _, err := coord.AcquireAfterProcessExit(context.Background(), "node-1", coordination.OwnerDeployment, newOwner, time.Minute); !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("legacy owner takeover error = %v, want ErrLeaseHeld", err)
	}
}

func TestReleaseRejectsALostLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	first, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")
	if _, err := acquire(t, coord, "op-2"); err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}

	if err := first.Release(context.Background()); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale Release error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	// The stale release must not have freed the new owner's lease.
	if row := readLease(t, db, "node-1"); row.OwnerID.String != "op-2" || row.Token != 2 {
		t.Fatalf("row after stale release = %+v, want op-2 with token 2", row)
	}
}

func TestReleaseAllowsReleasingAnExpiredLeaseStillOwned(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")

	// The owner may still release its own expired lease; nobody else has
	// taken over, so the ownership check passes.
	if err := lease.Release(context.Background()); err != nil {
		t.Fatalf("Release of own expired lease: %v", err)
	}
	second, err := acquire(t, coord, "op-2")
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	if second.FencingToken != 2 {
		t.Fatalf("token = %d, want 2", second.FencingToken)
	}
}

func TestAcquireValidatesArguments(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	cases := []struct {
		name      string
		nodeID    string
		ownerKind coordination.OwnerKind
		ownerID   string
		ttl       time.Duration
	}{
		{"empty node id", "", coordination.OwnerUserOperation, "op-1", time.Minute},
		{"empty owner kind", "node-1", "", "op-1", time.Minute},
		{"unknown owner kind", "node-1", "RECONCILE-X", "op-1", time.Minute},
		{"empty owner id", "node-1", coordination.OwnerUserOperation, "", time.Minute},
		{"zero ttl", "node-1", coordination.OwnerUserOperation, "op-1", 0},
		{"negative ttl", "node-1", coordination.OwnerUserOperation, "op-1", -time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := coord.Acquire(context.Background(), tc.nodeID, tc.ownerKind, tc.ownerID, tc.ttl)
			if !errors.Is(err, coordination.ErrInvalidArgument) {
				t.Fatalf("Acquire error = %v, want %v", err, coordination.ErrInvalidArgument)
			}
		})
	}
}

func TestAcquireRejectsAnUnknownNode(t *testing.T) {
	db := testDB(t)
	coord := coordination.NewCoordinator(db)

	_, err := coord.Acquire(context.Background(), "ghost", coordination.OwnerUserOperation, "op-1", time.Minute)
	if !errors.Is(err, coordination.ErrNodeNotFound) {
		t.Fatalf("Acquire error = %v, want %v", err, coordination.ErrNodeNotFound)
	}
}

func TestAcquireMapsSQLiteBusyToErrBusy(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/netdock.db"

	db1, err := database.Open(database.Config{Path: path, MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db1.Close() })
	if err := database.Migrate(context.Background(), db1); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	insertNode(t, db1, "node-1")

	// A second handle with a short busy timeout stands in for a competing
	// process that holds the SQLite write lock.
	db2, err := database.Open(database.Config{Path: path, MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 100})
	if err != nil {
		t.Fatalf("database.Open (short busy): %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	coord := coordination.NewCoordinator(db2)

	holder, err := db1.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`UPDATE nodes SET updated_at_ms = 1 WHERE id = 'node-1'`); err != nil {
		t.Fatalf("take write lock: %v", err)
	}

	start := time.Now()
	_, err = coord.Acquire(context.Background(), "node-1", coordination.OwnerUserOperation, "op-1", time.Minute)
	elapsed := time.Since(start)
	if !errors.Is(err, coordination.ErrBusy) {
		t.Fatalf("Acquire under write lock error = %v, want %v", err, coordination.ErrBusy)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Acquire took %v under contention, want a bounded busy timeout", elapsed)
	}

	// Once the lock is gone the same acquisition succeeds.
	if err := holder.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if _, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerUserOperation, "op-1", time.Minute); err != nil {
		t.Fatalf("Acquire after lock release: %v", err)
	}
}

// Side-effect gate: every mutation of derived state must pass AssertCurrent,
// which checks the fencing token, the ownership, the expiry, and the desired
// generation inside the caller's transaction.

func TestAssertCurrentPassesForTheLiveLeaseAndCurrentGeneration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return lease.AssertCurrent(tx, 0)
	})
	if err != nil {
		t.Fatalf("AssertCurrent: %v", err)
	}

	// Move the desired generation forward as a concurrent writer would.
	if _, err := db.Exec(`UPDATE nodes SET desired_generation = 1 WHERE id = 'node-1'`); err != nil {
		t.Fatalf("bump generation: %v", err)
	}
	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return lease.AssertCurrent(tx, 0)
	})
	if !errors.Is(err, coordination.ErrGenerationChanged) {
		t.Fatalf("AssertCurrent with stale generation error = %v, want %v", err, coordination.ErrGenerationChanged)
	}
	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return lease.AssertCurrent(tx, 1)
	})
	if err != nil {
		t.Fatalf("AssertCurrent with current generation: %v", err)
	}
}

func TestAssertCurrentRejectsAStaleToken(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	first, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")
	if _, err := acquire(t, coord, "op-2"); err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}

	// The generation still matches, but the token does not: the stale owner
	// must not be able to authorize any side effect.
	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return first.AssertCurrent(tx, 0)
	})
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("AssertCurrent with stale token error = %v, want %v", err, coordination.ErrLeaseLost)
	}
}

func TestAssertCurrentRejectsAnExpiredLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	backdate(t, db, "node-1")

	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return lease.AssertCurrent(tx, 0)
	})
	if !errors.Is(err, coordination.ErrLeaseExpired) {
		t.Fatalf("AssertCurrent with expired lease error = %v, want %v", err, coordination.ErrLeaseExpired)
	}
}

func TestAssertCurrentValidatesArguments(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	if err := lease.AssertCurrent(nil, 0); !errors.Is(err, coordination.ErrInvalidArgument) {
		t.Fatalf("AssertCurrent with nil tx error = %v, want %v", err, coordination.ErrInvalidArgument)
	}
	err = database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return lease.AssertCurrent(tx, -1)
	})
	if !errors.Is(err, coordination.ErrInvalidArgument) {
		t.Fatalf("AssertCurrent with negative generation error = %v, want %v", err, coordination.ErrInvalidArgument)
	}
}

// The persisted row always satisfies the schema invariants, whatever the
// history of acquisitions, releases, and takeovers was.
func TestLeaseRowInvariantsHoldAfterEveryOperation(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	lease, err := acquire(t, coord, "op-1")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := lease.Renew(context.Background(), time.Minute); err != nil {
		t.Fatalf("Renew: %v", err)
	}
	backdate(t, db, "node-1")
	if _, err := acquire(t, coord, "op-2"); err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}
	if err := lease.Release(context.Background()); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale Release: %v", err)
	}

	// The CHECK constraints of the reviewed schema are the invariant
	// definition: either the row is completely free or it is held with
	// expires > acquired. A plain read through a fresh statement verifies
	// the stored state is consistent.
	row := readLease(t, db, "node-1")
	held := row.OwnerKind != ""
	if held {
		if !row.OwnerID.Valid || !row.Acquired.Valid || !row.Expires.Valid {
			t.Fatalf("held row is incomplete: %+v", row)
		}
		if row.Expires.Int64 <= row.Acquired.Int64 {
			t.Fatalf("held row expires %d not after acquired %d", row.Expires.Int64, row.Acquired.Int64)
		}
	} else {
		if row.OwnerID.Valid || row.Acquired.Valid || row.Expires.Valid {
			t.Fatalf("free row carries owner fields: %+v", row)
		}
	}
}
