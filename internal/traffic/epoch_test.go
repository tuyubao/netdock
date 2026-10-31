package traffic

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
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

// TestCounterResetClosesTheEpochAndRestartsFromZero covers the counter
// rollback rule: the old epoch closes INCOMPLETE/COUNTER_RESET with a gap,
// a new epoch opens, and the current value counts from zero in it.
func TestCounterResetClosesTheEpochAndRestartsFromZero(t *testing.T) {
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
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500},
	}); err != nil {
		t.Fatalf("ApplySample: %v", err)
	}

	// The counter went backwards: the process restarted and the counters
	// reset without an observed identity change.
	result, err := repo.ApplySample(context.Background(), "node-1", epoch, []core.UserCounter{
		{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 30},
	})
	if err != nil {
		t.Fatalf("ApplySample after reset: %v", err)
	}
	if len(result.LedgerEntries) != 1 || result.LedgerEntries[0].DeltaBytes != 30 {
		t.Fatalf("ledger = %+v, want the 30 counted from zero in the new epoch", result.LedgerEntries)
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
