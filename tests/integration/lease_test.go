// Package integration contains multi-connection, multi-goroutine tests that
// run against a real file-backed SQLite database. They exercise the same
// concurrency and recovery behavior the backend will face in production,
// without any external process.
package integration

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/database"
)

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

func insertNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'STOPPED', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

// waitExpired polls the database clock until the held lease expires.
func waitExpired(t *testing.T, db *sql.DB, nodeID string) {
	t.Helper()
	var expires int64
	if err := db.QueryRow(
		`SELECT lease_expires_at_ms FROM node_mutation_leases WHERE node_id = ?`,
		nodeID).Scan(&expires); err != nil {
		t.Fatalf("read lease expiry: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var now int64
		if err := db.QueryRow(
			`SELECT CAST(unixepoch('subsec')*1000 AS INTEGER)`).Scan(&now); err != nil {
			t.Fatalf("read database clock: %v", err)
		}
		if now > expires {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("lease did not expire within 5s (expires %d, now %d)", expires, now)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestConcurrentAcquirersOnlyOneWinner checks that many coordinators racing
// for the same node lease produce exactly one holder, and that a second
// round after release continues the token sequence.
func TestConcurrentAcquirersOnlyOneWinner(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	coord := coordination.NewCoordinator(db)

	const contenders = 8
	run := func() (winners []*coordination.Lease, held int) {
		type result struct {
			lease *coordination.Lease
			err   error
		}
		results := make(chan result, contenders)
		var wg sync.WaitGroup
		for i := 0; i < contenders; i++ {
			wg.Add(1)
			go func(owner string) {
				defer wg.Done()
				lease, err := coord.Acquire(context.Background(), "node-1",
					coordination.OwnerUserOperation, owner, time.Minute)
				results <- result{lease, err}
			}(t.Name() + "/" + string(rune('a'+i)))
		}
		wg.Wait()
		close(results)
		for r := range results {
			switch {
			case r.err == nil:
				winners = append(winners, r.lease)
			case errors.Is(r.err, coordination.ErrLeaseHeld):
				held++
			default:
				t.Fatalf("unexpected acquire error: %v", r.err)
			}
		}
		return winners, held
	}

	first, held := run()
	if len(first) != 1 {
		t.Fatalf("first round winners = %d, want exactly 1", len(first))
	}
	if held != contenders-1 {
		t.Fatalf("first round rejected = %d, want %d", held, contenders-1)
	}
	if first[0].FencingToken != 1 {
		t.Fatalf("first round token = %d, want 1", first[0].FencingToken)
	}

	if err := first[0].Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	second, _ := run()
	if len(second) != 1 {
		t.Fatalf("second round winners = %d, want exactly 1", len(second))
	}
	if second[0].FencingToken != 2 {
		t.Fatalf("second round token = %d, want 2 (monotonic across releases)", second[0].FencingToken)
	}
}

// TestCrashRecoveryTakeover simulates a process that dies while holding a
// lease. A replacement coordinator (a fresh process) waits for the lease to
// expire and takes over with a higher token; every operation of the dead
// owner's lease object is fenced off.
func TestCrashRecoveryTakeover(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")

	// Process 1 acquires a short lease and "crashes": no Release, no cleanup.
	proc1 := coordination.NewCoordinator(db)
	dead, err := proc1.Acquire(context.Background(), "node-1",
		coordination.OwnerCheckpoint, "cp-1", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	waitExpired(t, db, "node-1")

	// Process 2 starts after the crash and takes over.
	proc2 := coordination.NewCoordinator(db)
	replacement, err := proc2.Acquire(context.Background(), "node-1",
		coordination.OwnerReconcile, "rec-1", time.Minute)
	if err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}
	if replacement.FencingToken != dead.FencingToken+1 {
		t.Fatalf("takeover token = %d, want %d", replacement.FencingToken, dead.FencingToken+1)
	}

	if err := dead.Renew(context.Background(), time.Minute); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("dead owner Renew error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	if err := dead.Release(context.Background()); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("dead owner Release error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	if err := database.WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		return dead.AssertCurrent(tx, 0)
	}); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("dead owner AssertCurrent error = %v, want %v", err, coordination.ErrLeaseLost)
	}
}

// TestBusyContentionKeepsLeaseStateConsistent holds the SQLite write lock on
// one connection while contenders hammer the lease table on another. Every
// outcome must be a classified coordination error and the persisted row must
// satisfy the schema invariants afterwards.
func TestBusyContentionKeepsLeaseStateConsistent(t *testing.T) {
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

	db2, err := database.Open(database.Config{Path: path, MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 100})
	if err != nil {
		t.Fatalf("database.Open (short busy): %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	coord := coordination.NewCoordinator(db2)

	holder, err := db1.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, err := holder.Exec(`UPDATE nodes SET updated_at_ms = 1 WHERE id = 'node-1'`); err != nil {
		t.Fatalf("take write lock: %v", err)
	}

	var (
		mu         sync.Mutex
		successes  int
		classified int
	)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(owner string) {
			defer wg.Done()
			for attempt := 0; attempt < 15; attempt++ {
				lease, err := coord.Acquire(context.Background(), "node-1",
					coordination.OwnerDesiredWrite, owner, 10*time.Second)
				mu.Lock()
				switch {
				case err == nil:
					successes++
					mu.Unlock()
					if err := lease.Release(context.Background()); err != nil {
						t.Errorf("Release under contention: %v", err)
					}
				case errors.Is(err, coordination.ErrLeaseHeld),
					errors.Is(err, coordination.ErrBusy):
					classified++
					mu.Unlock()
				default:
					mu.Unlock()
					t.Errorf("unclassified error under contention: %v", err)
				}
			}
		}(t.Name() + "/worker-" + string(rune('a'+i)))
	}

	// Keep the write lock long enough to force busy timeouts, then release it
	// so the contenders can win.
	time.Sleep(300 * time.Millisecond)
	if err := holder.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	wg.Wait()

	if successes == 0 {
		t.Fatal("no acquisition succeeded at all, want at least one")
	}
	if classified == 0 {
		t.Fatal("no contention was observed, want some classified rejections")
	}

	// Final state must satisfy the reviewed CHECK invariants.
	var (
		ownerKindRaw sql.NullString
		ownerID      sql.NullString
		token        int64
		acquired     sql.NullInt64
		expires      sql.NullInt64
	)
	if err := db2.QueryRow(`SELECT owner_kind, owner_id, fencing_token,
		acquired_at_ms, lease_expires_at_ms
		FROM node_mutation_leases WHERE node_id = 'node-1'`).Scan(
		&ownerKindRaw, &ownerID, &token, &acquired, &expires); err != nil {
		t.Fatalf("read final row: %v", err)
	}
	ownerKind := ""
	if ownerKindRaw.Valid {
		ownerKind = ownerKindRaw.String
	}
	if token <= 0 {
		t.Fatalf("final token = %d, want positive", token)
	}
	if ownerKind == "" {
		if ownerID.Valid || acquired.Valid || expires.Valid {
			t.Fatalf("free row carries owner fields: %q %v %v %v", ownerKind, ownerID, acquired, expires)
		}
	} else {
		if !ownerID.Valid || !acquired.Valid || !expires.Valid || expires.Int64 <= acquired.Int64 {
			t.Fatalf("held row violates invariants: %q %v %v %v", ownerKind, ownerID, acquired, expires)
		}
	}
}
