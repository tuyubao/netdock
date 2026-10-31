package traffic

import (
	"context"
	"testing"

	"netdock/internal/core"
)

// TestLogicalResetStartsWithANewCycleBaseline covers the logical reset
// contract: no StatsService reset is called, no ledger row is deleted, and
// the new cycle carries the cumulative usage as its baseline.
func TestLogicalResetStartsWithANewCycleBaseline(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)
	cycles := NewCycleService(repo)

	if err := cycles.EnsureOpen(context.Background(), "user-a"); err != nil {
		t.Fatalf("EnsureOpen: %v", err)
	}
	if _, err := manager.Observe(context.Background(), "node-1", identity(41), false, false); err != nil {
		t.Fatalf("first Observe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 1000},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	cycle, err := cycles.ResetLogical(context.Background(), "user-a")
	if err != nil {
		t.Fatalf("ResetLogical: %v", err)
	}
	if cycle.Reason != "MANUAL_RESET" {
		t.Fatalf("cycle reason = %s, want MANUAL_RESET", cycle.Reason)
	}
	if cycle.BaselineBytes != 1000 {
		t.Fatalf("baseline = %d, want the cumulative 1000", cycle.BaselineBytes)
	}

	// The ledger is untouched: the reset is purely logical.
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 {
		t.Fatalf("%d ledger entries after the logical reset, want still 1", entries)
	}
	var openCycles int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_cycles WHERE user_id='user-a' AND ends_at_ms IS NULL`).Scan(&openCycles); err != nil {
		t.Fatalf("count open cycles: %v", err)
	}
	if openCycles != 1 {
		t.Fatalf("%d open cycles, want exactly 1", openCycles)
	}
}

// TestEnsureOpenCycleIsIdempotent covers repeated opens: one CREATED cycle,
// and only one.
func TestEnsureOpenCycleIsIdempotent(t *testing.T) {
	db := testDB(t)
	insertUser(t, db, "user-a")
	cycles := NewCycleService(NewRepository(db))

	if err := cycles.EnsureOpen(context.Background(), "user-a"); err != nil {
		t.Fatalf("first EnsureOpen: %v", err)
	}
	if err := cycles.EnsureOpen(context.Background(), "user-a"); err != nil {
		t.Fatalf("second EnsureOpen: %v", err)
	}
	var cyclesCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_cycles WHERE user_id='user-a'`).Scan(&cyclesCount); err != nil {
		t.Fatalf("count cycles: %v", err)
	}
	if cyclesCount != 1 {
		t.Fatalf("%d cycles, want exactly 1", cyclesCount)
	}
}

// TestUserUsageSumsTheLedgerSinceTheCycle covers the query contract: only
// observable deltas are summed, per direction, from the cycle start.
func TestUserUsageSumsTheLedgerSinceTheCycle(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)
	cycles := NewCycleService(repo)
	query := NewLedgerQuery(db)

	if err := cycles.EnsureOpen(context.Background(), "user-a"); err != nil {
		t.Fatalf("EnsureOpen: %v", err)
	}
	// The production flow seeds the zero cursor before the user reaches
	// the runtime, so the first observed counter counts in full.
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 300},
		{RuntimeKey: "nd:a", Direction: core.DirectionDownlink, Bytes: 120},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 350},
		{RuntimeKey: "nd:a", Direction: core.DirectionDownlink, Bytes: 120},
	}); err != nil {
		t.Fatalf("second ApplySample: %v", err)
	}

	usage, err := query.UserUsage(context.Background(), "user-a")
	if err != nil {
		t.Fatalf("UserUsage: %v", err)
	}
	if usage[core.DirectionUplink] != 350 || usage[core.DirectionDownlink] != 120 {
		t.Fatalf("usage = %v, want UPLINK 350 / DOWNLINK 120", usage)
	}
}
