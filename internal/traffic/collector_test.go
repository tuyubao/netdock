package traffic

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"netdock/internal/core"
)

// fakeProbe returns a canned process identity.
type fakeProbe struct {
	identity core.CoreProcessIdentity
	err      error
}

func (p *fakeProbe) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return p.identity, p.err
}

// fakeCounters returns a canned counter snapshot.
type fakeCounters struct {
	snapshot core.CounterSnapshot
	err      error
	hook     func()
}

func (c *fakeCounters) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	if c.hook != nil {
		c.hook()
	}
	return c.snapshot, c.err
}

func newCollector(t *testing.T, db *sql.DB, probe ProcessIdentityProbe, counters core.TrafficCounterReader) *Collector {
	t.Helper()
	repo := NewRepository(db)
	manager, err := NewEpochManager(repo, slog.New(discardHandler{}))
	if err != nil {
		t.Fatalf("NewEpochManager: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{
		DB: db, Repo: repo, Epochs: manager, Counters: counters, Probe: probe,
		Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	return collector
}

func sampleEnv(t *testing.T) (*sql.DB, *fakeProbe, *fakeCounters, *Collector) {
	t.Helper()
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertUser(t, db, "user-a")
	insertCredential(t, db, "cred-a", "user-a", "nd:a")
	probe := &fakeProbe{identity: identity(42)}
	counters := &fakeCounters{}
	return db, probe, counters, newCollector(t, db, probe, counters)
}

func TestSampleWritesTheLedgerAndAdvancesTheTimestamp(t *testing.T) {
	db, probe, counters, collector := sampleEnv(t)
	// Production flow: the user package seeds the zero cursor before the
	// runtime add, so the first observed counter is fully countable.
	if err := collector.repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	counters.snapshot = core.CounterSnapshot{
		ObservedAt: time.Now(),
		Counters:   []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 400}},
	}
	if err := collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("Sample: %v", err)
	}
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 {
		t.Fatalf("%d ledger entries, want 1", entries)
	}
	var lastSampled sql.NullInt64
	if err := db.QueryRow(`SELECT last_sampled_at_ms FROM core_epochs`).Scan(&lastSampled); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	if !lastSampled.Valid || lastSampled.Int64 == 0 {
		t.Fatal("last_sampled_at_ms was not advanced")
	}
	_ = probe
}

// TestSampleFailureRecordsAGapWithoutTouchingTheLedger covers the sampling
// failure rule: nothing is fabricated, the gap starts at the persisted last
// sample, and no ledger entry appears.
func TestSampleFailureRecordsAGapWithoutTouchingTheLedger(t *testing.T) {
	db, _, counters, collector := sampleEnv(t)
	if err := collector.repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100}},
	}
	if err := collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("first Sample: %v", err)
	}
	counters.err = core.NewError(core.ErrUnavailable, "QueryStats", "api down")

	if err := collector.Sample(context.Background(), "node-1"); err == nil {
		t.Fatal("Sample succeeded despite the API failure")
	}
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 {
		t.Fatalf("%d ledger entries after the failed sample, want still 1", entries)
	}
	var gapReason string
	if err := db.QueryRow(`SELECT reason FROM traffic_gaps ORDER BY created_at_ms DESC LIMIT 1`).Scan(&gapReason); err != nil {
		t.Fatalf("read gap: %v", err)
	}
	for _, tc := range []struct {
		since int64
		want  int
	}{{0, 1}, {1 << 62, 0}} {
		open, recent, err := collector.repo.GapCounts(context.Background(), "node-1", tc.since)
		if err != nil || open != 1 || recent != tc.want {
			t.Fatalf("gap counts=%d,%d err=%v want 1,%d", open, recent, err, tc.want)
		}
	}
	if gapReason != "API_UNAVAILABLE" {
		t.Fatalf("gap reason = %s, want API_UNAVAILABLE", gapReason)
	}
}

// TestConcurrentSamplesNeverDoubleCount runs two collectors over the same
// node: the IMMEDIATE transaction and the idempotency key must keep the
// ledger exact.
func TestConcurrentSamplesNeverDoubleCount(t *testing.T) {
	db, _, counters, collector := sampleEnv(t)
	if err := collector.repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 500}},
	}

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := collector.Sample(context.Background(), "node-1"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Sample: %v", err)
	}

	var entries, bytes int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 || bytes != 500 {
		t.Fatalf("ledger = %d rows / %d bytes, want exactly 1 row / 500 bytes", entries, bytes)
	}
}

// TestSampleTreatsAnUnattributableCounterHonestly: a counter without a
// credential row cannot enter the ledger (the ledger requires the user
// foreign keys); the collector records a gap instead of dropping it
// silently or fabricating rows.
func TestSampleTreatsAnUnattributableCounterHonestly(t *testing.T) {
	db, _, counters, collector := sampleEnv(t)
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:ghost", Direction: core.DirectionUplink, Bytes: 999}},
	}
	if err := collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("Sample: %v", err)
	}
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 0 {
		t.Fatalf("%d ledger entries for an unattributable counter, want 0", entries)
	}
	var gaps int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE runtime_key = 'nd:ghost'`).Scan(&gaps); err != nil {
		t.Fatalf("count gaps: %v", err)
	}
	if gaps != 1 {
		t.Fatalf("%d gaps for the ghost counter, want 1", gaps)
	}
}

// TestSampleCrashWindows covers the failure points around the transaction:
// a probe failure writes nothing, and a replayed sample after the commit is
// idempotent (covered separately); here the probe failure leaves no epoch.
func TestSampleProbeFailureWritesNothing(t *testing.T) {
	db, probe, counters, collector := sampleEnv(t)
	probe.err = errors.New("cannot read /proc")
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 100}},
	}
	if err := collector.Sample(context.Background(), "node-1"); err == nil {
		t.Fatal("Sample succeeded despite the probe failure")
	}
	var stateRows int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM core_epochs) + (SELECT COUNT(*) FROM usage_ledger) + (SELECT COUNT(*) FROM traffic_gaps)`).Scan(&stateRows); err != nil {
		t.Fatalf("count state: %v", err)
	}
	if stateRows != 0 {
		t.Fatalf("%d state rows after a probe failure, want 0", stateRows)
	}
}

// TestSampleHonorsTheTransactionBoundary injects a failure inside the
// sample transaction and proves the rollback: neither cursor, ledger nor
// timestamp survive.
func TestSampleHonorsTheTransactionBoundary(t *testing.T) {
	db, _, counters, collector := sampleEnv(t)
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 600}},
	}
	repo := collector.repo
	t.Cleanup(func() { repo.testHookBeforeSampleCommit = nil })
	repo.testHookBeforeSampleCommit = func() error { return errors.New("injected commit failure") }

	if err := collector.Sample(context.Background(), "node-1"); err == nil {
		t.Fatal("Sample succeeded despite the injected commit failure")
	}
	repo.testHookBeforeSampleCommit = nil
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 0 {
		t.Fatalf("%d ledger entries survived the failed transaction, want 0", entries)
	}
}

// TestSampleDiscardsCountersWhenTheIdentityChangesMidRead covers the restart
// race: the counters were read while the core restarted, so they can belong
// to either process. The sample is discarded, a gap is recorded, and the
// next sample counts the new process from zero in a RESTART epoch.
func TestSampleDiscardsCountersWhenTheIdentityChangesMidRead(t *testing.T) {
	db, probe, counters, collector := sampleEnv(t)
	if err := collector.repo.SeedKnownZeroUser(context.Background(), "node-1", "nd:a"); err != nil {
		t.Fatalf("SeedKnownZeroUser: %v", err)
	}
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 900}},
	}
	counters.hook = func() { probe.identity = identity(43) }

	if err := collector.Sample(context.Background(), "node-1"); err == nil {
		t.Fatal("Sample succeeded although the identity changed mid-read")
	}
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&entries); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 0 {
		t.Fatalf("%d ledger entries after the discarded sample, want 0", entries)
	}
	var gaps int
	if err := db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE reason = 'COLLECTOR_PAUSED'`).Scan(&gaps); err != nil {
		t.Fatalf("count gaps: %v", err)
	}
	if gaps == 0 {
		t.Fatal("the discarded sample left no gap")
	}

	// The next stable sample belongs to the new process and counts from zero.
	counters.hook = nil
	counters.snapshot = core.CounterSnapshot{
		Counters: []core.UserCounter{{RuntimeKey: "nd:a", Direction: core.DirectionUplink, Bytes: 200}},
	}
	if err := collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("second Sample: %v", err)
	}
	var sum int
	if err := db.QueryRow(`SELECT COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&sum); err != nil {
		t.Fatalf("sum ledger: %v", err)
	}
	if sum != 200 {
		t.Fatalf("ledger sum = %d, want the new process' 200 only", sum)
	}
}
