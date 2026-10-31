package traffic

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/database"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path:          filepath.Join(t.TempDir(), "netdock.db"),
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
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'ACTIVE', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

func insertUser(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'ACTIVE', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
}

func insertCredential(t *testing.T, db *sql.DB, id, userID, runtimeKey string) {
	t.Helper()
	// The node and the inbound are shared by every test of the node; the
	// helper tolerates the ones that already inserted them.
	if _, err := db.Exec(`INSERT OR IGNORE INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1', 'node-1', 'xray', '127.0.0.1:10085', 'ACTIVE', 0, 0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','node-1','trojan-tls','trojan',1,'0.0.0.0',8443,'{}','{}',0,0)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO user_credentials
		(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext,
		 secret_nonce, key_version, desired_present, sync_state, generation,
		 created_at_ms, updated_at_ms)
		VALUES (?, ?, 'ib-1', 'trojan', ?, X'00',
		        X'000000000000000000000000000000', 0, 1, 'IN_SYNC', 1, 0, 0)`,
		id, userID, runtimeKey); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
}

func identity(pid int) core.CoreProcessIdentity {
	return core.CoreProcessIdentity{
		PID:           pid,
		StartedAt:     time.Unix(1000, 0),
		UptimeSeconds: 1,
	}
}

func newEpochManager(t *testing.T, db *sql.DB) *EpochManager {
	t.Helper()
	manager, err := NewEpochManager(NewRepository(db), slog.New(discardHandler{}))
	if err != nil {
		t.Fatalf("NewEpochManager: %v", err)
	}
	return manager
}

// TestFirstSampleClassification covers the four baseline kinds of
// ARCHITECTURE_DESIGN.md section 7.2: a seeded new user counts its whole
// first counter from zero, a fresh process epoch counts every desired user
// from zero, a continuous epoch uses the persisted cursor, and a takeover
// writes a zero delta with a gap.
func TestFirstSampleClassification(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	// A first observation discovers the running core (takeover semantics);
	// the identity change to process 42 opens a RESTART epoch in which
	// every counter counts from zero.
	if _, err := manager.Observe(context.Background(), "node-1", identity(41), false, false); err != nil {
		t.Fatalf("first Observe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if epoch.Reason != "RESTART" {
		t.Fatalf("epoch reason = %s, want RESTART", epoch.Reason)
	}
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 900},
	})
	if err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 900 {
		t.Fatalf("ledger = %+v, want one entry of 900 counted from zero", result.LedgerEntries)
	}
	if len(result.Gaps) != 0 {
		t.Fatalf("gaps = %+v, want none for a known-zero epoch", result.Gaps)
	}

	// Second sample of the same epoch: CONTINUOUS delta from the cursor.
	next, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("second Observe: %v", err)
	}
	if next.ID != epoch.ID {
		t.Fatalf("second epoch = %s, want the same epoch %s", next.ID, epoch.ID)
	}
	result, err = repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 1050},
	})
	if err != nil {
		t.Fatalf("second ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 150 {
		t.Fatalf("ledger = %+v, want one entry of 150", result.LedgerEntries)
	}
}

// TestSeededNewUserCountsFromZero pins the Task 7 integration contract: a
// KNOWN_ZERO_NEW_USER cursor seeded before AddUser makes the whole first
// counter a ledger delta, even when the epoch predates the user.
func TestSeededNewUserCountsFromZero(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	// The epoch exists before the user is added (an established process).
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	// Task 7 wires this call before AddRuntimeUser.
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}

	// The first observed counter is entirely new-user traffic.
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionDownlink, Bytes: 700},
	})
	if err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 700 {
		t.Fatalf("ledger = %+v, want the whole 700 counted from zero", result.LedgerEntries)
	}
	if result.LedgerEntries[0].CounterBefore != 0 || result.LedgerEntries[0].CounterAfter != 700 {
		t.Fatalf("entry = %+v, want before=0 after=700", result.LedgerEntries[0])
	}
}

// TestTakeoverBaselineIsNotCounted covers the UNKNOWN_TAKEOVER rule: a
// counter discovered without a known-zero basis is baselined at its current
// value, a gap is recorded, and no traffic is fabricated.
func TestTakeoverBaselineIsNotCounted(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	// NetDock discovers an already-running Xray with existing counters.
	epoch, err := manager.Observe(context.Background(), "node-1", identity(77), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if epoch.Reason != "DISCOVERED" {
		t.Fatalf("epoch reason = %s, want DISCOVERED", epoch.Reason)
	}
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 12345},
	})
	if err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 0 {
		t.Fatalf("ledger = %+v, want no entries for a takeover baseline", result.LedgerEntries)
	}
	if len(result.Gaps) != 1 {
		t.Fatalf("gaps = %+v, want the UNKNOWN_TAKEOVER_BASELINE gap", result.Gaps)
	}

	// The next sample continues from the baselined cursor.
	next, err := manager.Observe(context.Background(), "node-1", identity(77), false, false)
	if err != nil {
		t.Fatalf("second Observe: %v", err)
	}
	result, err = repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 13000},
	})
	if err != nil {
		t.Fatalf("second ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 655 {
		t.Fatalf("ledger = %+v, want the post-takeover delta of 655", result.LedgerEntries)
	}
}

// TestCounterResetClosesTheEpochAndBaselinesConservatively covers the
// counter rollback rule: the old epoch closes INCOMPLETE/COUNTER_RESET with
// a gap, a replacement epoch opens, and the unprovable first value is
// baselined with a zero delta instead of being claimed as recovered
// traffic; the following sample counts normally from that baseline.
func TestCounterResetClosesTheEpochAndBaselinesConservatively(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	// The counter went backwards: the counter restarted, but neither the
	// reset moment nor the new origin is proven.
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 30},
	})
	if err != nil {
		t.Fatalf("ApplySample after reset: %v", err)
	}
	if len(result.LedgerEntries) != 0 {
		t.Fatalf("ledger = %+v, want no entry for the unprovable first value", result.LedgerEntries)
	}
	if result.NewEpoch == nil || result.NewEpoch.Reason != "COUNTER_RESET" {
		t.Fatalf("NewEpoch = %+v, want a COUNTER_RESET epoch", result.NewEpoch)
	}
	if len(result.Gaps) != 1 || result.Gaps[0].Reason != "COUNTER_RESET" {
		t.Fatalf("gaps = %+v, want one COUNTER_RESET gap", result.Gaps)
	}
	var integrity, anomaly string
	if err := db.QueryRow(`SELECT integrity_status, COALESCE(anomaly_reason,'')
		FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity, &anomaly); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if integrity != "INCOMPLETE" || anomaly != "COUNTER_RESET" {
		t.Fatalf("old epoch = %s/%s, want INCOMPLETE/COUNTER_RESET", integrity, anomaly)
	}

	// The next sample counts from the conservative baseline.
	next, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe after reset: %v", err)
	}
	result, err = repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 80},
	})
	if err != nil {
		t.Fatalf("post-reset ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 50 {
		t.Fatalf("ledger = %+v, want the 50 delta after the baseline", result.LedgerEntries)
	}
}

// TestReplayingTheSameSampleIsIdempotent pins the idempotency key: the same
// window must never enter the ledger twice.
func TestReplayingTheSameSampleIsIdempotent(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	if _, err := manager.Observe(context.Background(), "node-1", identity(41), false, false); err != nil {
		t.Fatalf("first Observe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	sample := []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 900}}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, sample); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, sample); err != nil {
		t.Fatalf("replayed ApplySample: %v", err)
	}
	var entries, bytes int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 || bytes != 900 {
		t.Fatalf("ledger = %d rows / %d bytes, want 1 row / 900 bytes", entries, bytes)
	}
}

// TestObserveClosesAnUngracefulExitIncomplete covers the identity-change
// rule: without an orderly final sample the old epoch is INCOMPLETE with
// the gap beginning at the persisted last sample.
func TestObserveClosesAnUngracefulExitIncomplete(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	next, err := manager.Observe(context.Background(), "node-1", identity(43), false, false)
	if err != nil {
		t.Fatalf("Observe after the exit: %v", err)
	}
	if next.ID == epoch.ID {
		t.Fatal("the new identity reused the old epoch")
	}
	var integrity, anomaly string
	var incompleteSince sql.NullInt64
	if err := db.QueryRow(`SELECT integrity_status, COALESCE(anomaly_reason,''), incomplete_since_ms
		FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity, &anomaly, &incompleteSince); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if integrity != "INCOMPLETE" || anomaly != "UNGRACEFUL_EXIT" || !incompleteSince.Valid {
		t.Fatalf("old epoch = %s/%s since %v, want INCOMPLETE/UNGRACEFUL_EXIT since the last sample", integrity, anomaly, incompleteSince)
	}
	// The gap begins at the persisted last sample, not the poll interval.
	var gapStarted int64
	var gapReason string
	if err := db.QueryRow(`SELECT reason, started_at_ms FROM traffic_gaps
		WHERE core_epoch_id = ? AND reason = 'UNGRACEFUL_EXIT'`, epoch.ID).Scan(&gapReason, &gapStarted); err != nil {
		t.Fatalf("read gap: %v", err)
	}
	if gapStarted != incompleteSince.Int64 {
		t.Fatalf("gap started at %d, want %d (the last sample)", gapStarted, incompleteSince.Int64)
	}
}

// TestObserveClosesAnOrderlyFinalSampleComplete covers the controlled
// shutdown rule: the orderly flag closes the epoch COMPLETE without a gap.
func TestObserveClosesAnOrderlyFinalSampleComplete(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	// Seed the user so the sample produces no takeover gap; the test
	// isolates the orderly-close behavior.
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	if _, err := manager.Observe(context.Background(), "node-1", identity(43), true, false); err != nil {
		t.Fatalf("Observe after the orderly stop: %v", err)
	}
	var integrity string
	if err := db.QueryRow(`SELECT integrity_status FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if integrity != "COMPLETE" {
		t.Fatalf("old epoch integrity = %s, want COMPLETE", integrity)
	}
	var gaps int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE core_epoch_id = ?`, epoch.ID).Scan(&gaps); err != nil {
		t.Fatalf("count gaps: %v", err)
	}
	if gaps != 0 {
		t.Fatalf("%d gaps for an orderly close, want 0", gaps)
	}
}

// TestObserveTreatsAmbiguousIdentityAsIncomplete covers the probe failure
// rule: without an identity there is no continuity proof, so the epoch
// closes INCOMPLETE/IDENTITY_AMBIGUOUS.
func TestObserveTreatsAmbiguousIdentityAsIncomplete(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	next, err := manager.Observe(context.Background(), "node-1", core.CoreProcessIdentity{}, false, false)
	if err != nil {
		t.Fatalf("ambiguous Observe: %v", err)
	}
	if next.ID == epoch.ID {
		t.Fatal("the ambiguous identity reused the old epoch")
	}
	var anomaly string
	if err := db.QueryRow(`SELECT COALESCE(anomaly_reason,'') FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&anomaly); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if anomaly != "IDENTITY_AMBIGUOUS" {
		t.Fatalf("anomaly = %s, want IDENTITY_AMBIGUOUS", anomaly)
	}
}

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

// TestLedgerIdempotencyKeyIncludesTheRuntimeKey pins the fix for the
// cross-user de-duplication defect: two users with the same counter window
// in the same epoch and direction must both be ledgered.
func TestLedgerIdempotencyKeyIncludesTheRuntimeKey(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertUser(t, db, "user-b")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	insertCredential(t, db, "cred-b", "user-b", "nd:b")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	if _, err := manager.Observe(context.Background(), "node-1", identity(41), false, false); err != nil {
		t.Fatalf("first Observe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
		{RuntimeKey: "nd:b", Direction: core.DirectionUplink, Bytes: 500},
	})
	if err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 2 {
		t.Fatalf("ledger entries = %d, want 2 (one per user with the same window)", len(result.LedgerEntries))
	}
	var rows, sum int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&rows, &sum); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if rows != 2 || sum != 1000 {
		t.Fatalf("ledger = %d rows / %d bytes, want 2 rows / 1000 bytes", rows, sum)
	}
}

// TestPartialIdentityIsAmbiguousNotARestart pins the identity trust rule: a
// probe that returns a PID without a start time cannot prove a process
// restart, so no zero baseline may be assumed.
func TestPartialIdentityIsAmbiguousNotARestart(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	// The probe lost the start time: the identity is not trustworthy.
	partial := core.CoreProcessIdentity{PID: 42, UptimeSeconds: 2}
	next, err := manager.Observe(context.Background(), "node-1", partial, false, false)
	if err != nil {
		t.Fatalf("partial Observe: %v", err)
	}
	if next.ID == epoch.ID {
		t.Fatal("the partial identity kept the epoch open; continuity cannot be proven")
	}
	var anomaly string
	if err := db.QueryRow(`SELECT COALESCE(anomaly_reason,'') FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&anomaly); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if anomaly != "IDENTITY_AMBIGUOUS" {
		t.Fatalf("anomaly = %s, want IDENTITY_AMBIGUOUS", anomaly)
	}

	// The counter of the ambiguous epoch must not be counted from zero.
	result, err := repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 800},
	})
	if err != nil {
		t.Fatalf("ApplySample under the ambiguous epoch: %v", err)
	}
	if len(result.LedgerEntries) != 0 {
		t.Fatalf("ledger = %+v, want no zero-baseline entry without identity evidence", result.LedgerEntries)
	}
	if len(result.Gaps) != 1 {
		t.Fatalf("gaps = %+v, want the unknown-baseline gap", result.Gaps)
	}
}

// TestCounterResetDoesNotCountTheUnprovableFirstValue pins the reset rule:
// the first value after a rollback has no provable window, so it must be a
// gap-backed baseline, not a ledger delta, and other keys must not be
// recounted from zero.
func TestCounterResetDoesNotCountTheUnprovableFirstValue(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertUser(t, db, "user-b")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	insertCredential(t, db, "cred-b", "user-b", "nd:b")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	if _, err := manager.Observe(context.Background(), "node-1", identity(41), false, false); err != nil {
		t.Fatalf("first Observe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
		{RuntimeKey: "nd:b", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("first ApplySample: %v", err)
	}

	// nd:a rolled back; nd:b kept growing. The rollback proves nd:a reset,
	// but the first value of nd:a has no provable window, and nd:b must
	// only pay its incremental delta.
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 30},
		{RuntimeKey: "nd:b", Direction: core.DirectionUplink, Bytes: 600},
	})
	if err != nil {
		t.Fatalf("ApplySample after reset: %v", err)
	}
	if result.NewEpoch == nil || result.NewEpoch.Reason != "COUNTER_RESET" {
		t.Fatalf("NewEpoch = %+v, want COUNTER_RESET", result.NewEpoch)
	}
	if len(result.Gaps) != 1 || result.Gaps[0].RuntimeKey == nil || *result.Gaps[0].RuntimeKey != "nd:a" {
		t.Fatalf("gaps = %+v, want one gap for nd:a", result.Gaps)
	}
	for _, entry := range result.LedgerEntries {
		if entry.DeltaBytes == 30 {
			t.Fatalf("ledger = %+v, the unprovable first value was counted", result.LedgerEntries)
		}
		if entry.DeltaBytes == 600 {
			t.Fatalf("ledger = %+v, nd:b was recounted from zero", result.LedgerEntries)
		}
	}
	var deltaA, deltaB int
	if err := db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN runtime_key='nd:a' THEN delta_bytes END),0),
		COALESCE(SUM(CASE WHEN runtime_key='nd:b' THEN delta_bytes END),0)
		FROM usage_ledger l JOIN user_credentials c ON c.id = l.credential_id`).Scan(&deltaA, &deltaB); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	// nd:a keeps its provable pre-reset 500 and never counts the 30.
	if deltaA != 500 {
		t.Fatalf("nd:a ledgered %d bytes, want only the provable pre-reset 500", deltaA)
	}
	// nd:b keeps its 500 and adds only the incremental 100.
	if deltaB != 600 {
		t.Fatalf("nd:b ledgered %d bytes, want 500 + 100 (never recounted)", deltaB)
	}

	// The next sample counts the post-baseline delta of nd:a.
	next, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe after reset: %v", err)
	}
	result, err = repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 80},
	})
	if err != nil {
		t.Fatalf("post-reset ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 50 {
		t.Fatalf("ledger = %+v, want the 50 delta after the baseline", result.LedgerEntries)
	}
}

// TestEpochIdentityIgnoresWallClockAdjustments pins the identity comparison:
// PID + boot id + raw start ticks decide continuity, so a system clock
// adjustment never opens a new epoch, while a different boot does.
func TestEpochIdentityIgnoresWallClockAdjustments(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)

	id := core.CoreProcessIdentity{
		PID: 4242, BootID: "boot-a", StartTicks: 12345,
		StartedAt: time.Unix(1000, 0), UptimeSeconds: 1,
	}
	epoch, err := manager.Observe(context.Background(), "node-1", id, false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	// The wall clock jumped by an hour; the process did not restart.
	shifted := id
	shifted.StartedAt = time.Unix(1000+3600, 0)
	next, err := manager.Observe(context.Background(), "node-1", shifted, false, false)
	if err != nil {
		t.Fatalf("Observe after the clock jump: %v", err)
	}
	if next.ID != epoch.ID {
		t.Fatal("a wall clock adjustment opened a new epoch")
	}

	// A different boot with the same start ticks is a different process.
	rebooted := shifted
	rebooted.BootID = "boot-b"
	third, err := manager.Observe(context.Background(), "node-1", rebooted, false, false)
	if err != nil {
		t.Fatalf("Observe after the reboot: %v", err)
	}
	if third.ID == epoch.ID {
		t.Fatal("a different boot id kept the old epoch")
	}
	if third.Reason != "RESTART" {
		t.Fatalf("epoch reason = %s, want RESTART", third.Reason)
	}
}

// TestStaleEpochSampleIsRejected pins the late-sample rule: a sample whose
// epoch was already replaced must never be attributed to the new epoch.
func TestStaleEpochSampleIsRejected(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	oldEpoch, err := manager.Observe(context.Background(), "node-1", identity(41), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", oldEpoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("first ApplySample: %v", err)
	}
	newEpoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe after restart: %v", err)
	}

	// The delayed sample carries the old process' counter value.
	if _, err := repo.ApplySample(context.Background(), "node-1", oldEpoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 800},
	}); !errors.Is(err, ErrStaleSample) {
		t.Fatalf("stale ApplySample error = %v, want %v", err, ErrStaleSample)
	}
	var entries, sum int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &sum); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 || sum != 500 {
		t.Fatalf("ledger = %d rows / %d bytes, want only the old epoch's 500", entries, sum)
	}

	// The new epoch counts the new process' value from zero.
	result, err := repo.ApplySample(context.Background(), "node-1", newEpoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 200},
	})
	if err != nil {
		t.Fatalf("new ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 200 {
		t.Fatalf("ledger = %+v, want the new epoch's 200", result.LedgerEntries)
	}
}

// TestLegacyEpochWithoutIdentityIsNotTrusted pins the migration-0003 rule: a
// legacy epoch carries only a wall-clock start time, so an observed
// identity upgrade must not be treated as a trusted restart (which would
// assume a zero counter baseline).
func TestLegacyEpochWithoutIdentityIsNotTrusted(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	if _, err := db.Exec(`INSERT INTO core_epochs
		(id, node_id, pid, process_started_ms, reason, integrity_status, opened_at_ms)
		VALUES ('legacy-epoch','node-1',42,?, 'START','OPEN',1)`, time.Unix(1000, 0).UnixMilli()); err != nil {
		t.Fatalf("insert legacy epoch: %v", err)
	}
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	// The wall clock moved; the observed identity carries raw ticks.
	shifted := core.CoreProcessIdentity{
		PID: 42, BootID: "boot-a", StartTicks: 12345,
		StartedAt: time.Unix(4600, 0), UptimeSeconds: 1,
	}
	epoch, err := manager.Observe(context.Background(), "node-1", shifted, false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if epoch.ID == "legacy-epoch" {
		t.Fatal("the legacy epoch was treated as continuous without identity evidence")
	}
	var anomaly string
	if err := db.QueryRow(`SELECT COALESCE(anomaly_reason,'') FROM core_epochs WHERE id='legacy-epoch'`).Scan(&anomaly); err != nil {
		t.Fatalf("read legacy epoch: %v", err)
	}
	if anomaly != "IDENTITY_AMBIGUOUS" {
		t.Fatalf("legacy epoch anomaly = %s, want IDENTITY_AMBIGUOUS", anomaly)
	}
	if epoch.Reason != "UNKNOWN" {
		t.Fatalf("new epoch reason = %s, want UNKNOWN (no zero-baseline claim)", epoch.Reason)
	}
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 800},
	})
	if err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if len(result.LedgerEntries) != 0 {
		t.Fatalf("ledger = %+v, want no zero-baseline entry", result.LedgerEntries)
	}
	if len(result.Gaps) == 0 {
		t.Fatal("no gap was recorded for the untrusted legacy identity")
	}
}

// TestCloseOrderlyRequiresASuccessfulSample pins the shutdown rule: an epoch
// without a successful final sample is never marked COMPLETE.
func TestCloseOrderlyRequiresASuccessfulSample(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := manager.CloseOrderly(context.Background(), "node-1"); err != nil {
		t.Fatalf("CloseOrderly without a sample: %v", err)
	}
	var integrity string
	if err := db.QueryRow(`SELECT integrity_status FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	if integrity != "OPEN" {
		t.Fatalf("epoch integrity = %s after closing without a sample, want OPEN", integrity)
	}

	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}
	if err := manager.CloseOrderly(context.Background(), "node-1"); err != nil {
		t.Fatalf("CloseOrderly after a sample: %v", err)
	}
	if err := db.QueryRow(`SELECT integrity_status FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	if integrity != "COMPLETE" {
		t.Fatalf("epoch integrity = %s after a successful final sample, want COMPLETE", integrity)
	}
}

// TestConcurrentObservationAndStaleSamples exercises the core monitor and a
// collector racing: stale samples are rejected, ledger rows stay unique, and
// no sample is attributed to an epoch other than the one it was read under.
func TestConcurrentObservationAndStaleSamples(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(41), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			observed := identity(41)
			if i%2 == 0 {
				observed = identity(42)
			}
			_, _ = manager.Observe(context.Background(), "node-1", observed, false, false)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_, _ = repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
				{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: uint64(101 + i)},
			})
		}
	}()
	wg.Wait()

	var rows, sum int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&rows, &sum); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if rows == 0 {
		t.Fatal("no ledger rows were captured")
	}
	// The last counter value in the loop is 120; a stale sample must never
	// add more than the final observable counter.
	if sum > 120 {
		t.Fatalf("ledger sum = %d, cannot exceed the final sampled counter (120)", sum)
	}
	var distinct int
	if err := db.QueryRow(`SELECT COUNT(DISTINCT idempotency_key) FROM usage_ledger`).Scan(&distinct); err != nil {
		t.Fatalf("count keys: %v", err)
	}
	if distinct != rows {
		t.Fatalf("%d rows but %d distinct idempotency keys", rows, distinct)
	}
}

// Scenario A: NetDock shuts down orderly while Xray keeps running. The final
// sample closes the epoch COMPLETE; after NetDock restarts with the same
// identity the cursors must continue, the 200 bytes accumulated while
// NetDock was down must be ledgered once, and no UNGRACEFUL_EXIT gap may
// appear.
func TestOrderlyShutdownSameProcessResumesWithoutGap(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("ApplySample(500): %v", err)
	}
	if err := manager.CloseOrderly(context.Background(), "node-1"); err != nil {
		t.Fatalf("CloseOrderly: %v", err)
	}

	// NetDock restarts with the same PID, boot id and start ticks.
	next, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe after restart: %v", err)
	}
	if next.ID != epoch.ID {
		t.Fatalf("same-process resume opened a new epoch %s instead of reopening %s", next.ID, epoch.ID)
	}
	var integrity string
	var last int
	if err := db.QueryRow(`SELECT integrity_status FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&integrity); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	if integrity != "OPEN" {
		t.Fatalf("epoch integrity after resume = %s, want OPEN", integrity)
	}
	if err := db.QueryRow(`SELECT last_counter_bytes FROM traffic_cursors
		WHERE core_epoch_id = ? AND runtime_key = 'nd:a' AND direction = 'UPLINK'`, epoch.ID).Scan(&last); err != nil {
		t.Fatalf("read preserved cursor: %v", err)
	}
	if last != 500 {
		t.Fatalf("preserved cursor = %d, want 500", last)
	}
	result, err := repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 700},
	})
	if err != nil {
		t.Fatalf("ApplySample(700): %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 200 {
		t.Fatalf("ledger = %+v, want the 200 accumulated while NetDock was down", result.LedgerEntries)
	}
	var total, gaps int
	if err := db.QueryRow(`SELECT COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&total); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	if total != 700 {
		t.Fatalf("ledger total = %d, want 700", total)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE node_id='node-1'`).Scan(&gaps); err != nil {
		t.Fatalf("count gaps: %v", err)
	}
	if gaps != 0 {
		t.Fatalf("%d gaps were recorded for a continuous same-process resume", gaps)
	}
}

// Scenario B: NetDock shuts down orderly and Xray restarts while NetDock is
// down. Counters must not be treated as continuous; the new process is
// baselined conservatively, the downtime interval is an explicit gap, and
// the new process traffic is never attributed to the old epoch.
func TestOrderlyShutdownThenCoreRestartIsConservative(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	manager := newEpochManager(t, db)
	repo := NewRepository(db)

	epoch, err := manager.Observe(context.Background(), "node-1", identity(42), false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("ApplySample(500): %v", err)
	}
	if err := manager.CloseOrderly(context.Background(), "node-1"); err != nil {
		t.Fatalf("CloseOrderly: %v", err)
	}

	// The core restarted while NetDock was down: a different PID and ticks.
	next, err := manager.Observe(context.Background(), "node-1", identity(77), false, false)
	if err != nil {
		t.Fatalf("Observe after core restart: %v", err)
	}
	if next.ID == epoch.ID {
		t.Fatal("the new process reused the old epoch")
	}
	var copied int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_cursors WHERE core_epoch_id = ?`, next.ID).Scan(&copied); err != nil {
		t.Fatalf("count cursors: %v", err)
	}
	if copied != 0 {
		t.Fatalf("%d cursors were copied across a process restart, want 0", copied)
	}

	// The first observation of the new process is a baseline, not traffic.
	result, err := repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 200},
	})
	if err != nil {
		t.Fatalf("ApplySample(200): %v", err)
	}
	if len(result.LedgerEntries) != 0 {
		t.Fatalf("ledger = %+v, want no entry for the unobservable baseline", result.LedgerEntries)
	}
	if _, err := repo.ApplySample(context.Background(), "node-1", next, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 300},
	}); err != nil {
		t.Fatalf("ApplySample(300): %v", err)
	}
	var total int
	if err := db.QueryRow(`SELECT COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&total); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	if total != 600 {
		t.Fatalf("ledger total = %d, want 500 (old observed) + 0 (baseline) + 100 (new delta)", total)
	}
	var oldIntegrity string
	if err := db.QueryRow(`SELECT integrity_status FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&oldIntegrity); err != nil {
		t.Fatalf("read old epoch: %v", err)
	}
	if oldIntegrity != "COMPLETE" {
		t.Fatalf("old epoch integrity = %s, want COMPLETE", oldIntegrity)
	}
	var ungraceful int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE core_epoch_id = ? AND reason = 'UNGRACEFUL_EXIT'`, epoch.ID).Scan(&ungraceful); err != nil {
		t.Fatalf("count ungraceful gaps: %v", err)
	}
	if ungraceful != 0 {
		t.Fatal("an orderly shutdown was reported as an ungraceful exit")
	}
	var downtime int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE core_epoch_id = ? AND reason = 'COLLECTOR_PAUSED'`, epoch.ID).Scan(&downtime); err != nil {
		t.Fatalf("count downtime gaps: %v", err)
	}
	if downtime != 1 {
		t.Fatal("the interval between the final sample and the new process was not recorded as a gap")
	}
	var newEpochLedger int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger WHERE core_epoch_id = ? AND delta_bytes = 500`, next.ID).Scan(&newEpochLedger); err != nil {
		t.Fatalf("count new eaves: %v", err)
	}
	if newEpochLedger != 0 {
		t.Fatal("old-process bytes were attributed to the new epoch")
	}
}

// Reopening a same-process epoch clears the transient integrity/anomaly
// columns but must preserve the historical gap rows that record the loss.
func TestReopeningAnEpochPreservesGapTraceability(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	if _, err := db.Exec(`INSERT INTO core_epochs
		(id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
		 reason, integrity_status, anomaly_reason, incomplete_since_ms,
		 opened_at_ms, last_sampled_at_ms, closed_at_ms)
		VALUES ('legacy-open','node-1',42,'boot-a',12345,?, 'START','INCOMPLETE','API_UNAVAILABLE',500,100,500,900)`,
		time.Unix(1000, 0).UnixMilli()); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO traffic_gaps
		(id, node_id, core_epoch_id, reason, started_at_ms, ended_at_ms, details_json, created_at_ms)
		VALUES ('gap-1','node-1','legacy-open','API_UNAVAILABLE',500,900,'{"note":"historical"}',900)`); err != nil {
		t.Fatalf("insert gap: %v", err)
	}
	manager := newEpochManager(t, db)
	epoch, err := manager.Observe(context.Background(), "node-1", core.CoreProcessIdentity{
		PID: 42, BootID: "boot-a", StartTicks: 12345,
		StartedAt: time.Unix(1000, 0), UptimeSeconds: 1,
	}, false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if epoch.ID != "legacy-open" || epoch.Integrity != "OPEN" {
		t.Fatalf("epoch = %+v, want the same epoch reopened", epoch)
	}
	var gaps int
	var reason string
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(reason),'') FROM traffic_gaps WHERE core_epoch_id = 'legacy-open'`).Scan(&gaps, &reason); err != nil {
		t.Fatalf("read gaps: %v", err)
	}
	if gaps != 1 || reason != "API_UNAVAILABLE" {
		t.Fatalf("gaps = %d/%s, want the historical API_UNAVAILABLE gap preserved", gaps, reason)
	}
}
