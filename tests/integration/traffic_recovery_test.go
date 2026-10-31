package integration

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// trafficEnv wires the Task 7 user pipeline with the Task 8 seeder and
// collector: the exact production shape of the immediate-traffic contract.
type trafficEnv struct {
	db        *sql.DB
	core      *fakeCore
	coord     *coordination.Coordinator
	userRepo  *user.Repository
	store     *config.Store
	service   *user.Service
	worker    *user.OperationWorker
	collector *traffic.Collector
	counters  *trafficCounters
	probe     *trafficProbe
}

func (e *trafficEnv) runtimeKey(t *testing.T) string {
	t.Helper()
	var key string
	if err := e.db.QueryRow(`SELECT runtime_key FROM user_credentials`).Scan(&key); err != nil {
		t.Fatalf("read runtime key: %v", err)
	}
	return key
}

type trafficProbe struct {
	identity core.CoreProcessIdentity
}

func (p *trafficProbe) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return p.identity, nil
}

type trafficCounters struct {
	mu       sync.Mutex
	snapshot core.CounterSnapshot
	err      error
}

func (c *trafficCounters) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return core.CounterSnapshot{}, c.err
	}
	return c.snapshot, nil
}

func (c *trafficCounters) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *trafficCounters) set(counters ...core.UserCounter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshot = core.CounterSnapshot{ObservedAt: time.Now(), Counters: counters}
}

func newTrafficEnv(t *testing.T) *trafficEnv {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(database.Config{
		Path: filepath.Join(dir, "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1', 'node-1', 'xray', '127.0.0.1:10085', 'ACTIVE', 0, 0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1', 'node-1', 'trojan-tls', 'trojan', 1, '0.0.0.0', 8443,
		        '{"network":"tcp","security":"tls"}',
		        '{"enabled":true,"serverName":"example.com","certificateFile":"/tmp/netdock-test/cert.pem","keyFile":"/tmp/netdock-test/key.pem","alpn":["h2","http/1.1"]}',
		        0, 0)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}

	logger := slog.New(discardHandler{})
	cipher, err := secret.NewCipher(make([]byte, 32), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	userRepo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: make([]byte, 32)})
	coord := coordination.NewCoordinator(db)
	coreRuntime := newFakeCore()

	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(dir, "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: store, Renderer: fixedRenderer{}, Validator: acceptingValidator{}, Logger: logger,
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}

	trafficRepo := traffic.NewRepository(db)
	epochs, err := traffic.NewEpochManager(trafficRepo, logger)
	if err != nil {
		t.Fatalf("traffic.NewEpochManager: %v", err)
	}
	probe := &trafficProbe{identity: core.CoreProcessIdentity{PID: 42, StartedAt: time.Unix(1000, 0), UptimeSeconds: 1}}
	counters := &trafficCounters{}
	collector, err := traffic.NewCollector(traffic.CollectorConfig{
		DB: db, Repo: trafficRepo, Epochs: epochs, Counters: counters, Probe: probe, Logger: logger,
	})
	if err != nil {
		t.Fatalf("traffic.NewCollector: %v", err)
	}

	service, err := user.NewService(user.ServiceConfig{
		DB: db, Repo: userRepo, Coordinator: coord, Gate: deployment.NewRepository(db),
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("user.NewService: %v", err)
	}
	worker, err := user.NewOperationWorker(user.WorkerConfig{
		DB: db, Repo: userRepo, Coordinator: coord, Gate: deployment.NewRepository(db),
		Checkpointer: checkpointer, Adapter: coreRuntime, ZeroSeeder: trafficRepo, Logger: logger,
	})
	if err != nil {
		t.Fatalf("user.NewOperationWorker: %v", err)
	}
	return &trafficEnv{
		db: db, core: coreRuntime, coord: coord, userRepo: userRepo, store: store,
		service: service, worker: worker, collector: collector, counters: counters, probe: probe,
	}
}

// TestImmediateTrafficAfterUserCreationIsFullyLedgered covers the plan's
// regression scenario: the worker seeds the zero cursor before
// AddRuntimeUser, and the first observed counter — arriving before any
// periodic sample — is one complete ledger delta.
func TestImmediateTrafficAfterUserCreationIsFullyLedgered(t *testing.T) {
	e := newTrafficEnv(t)

	if _, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "immediate-traffic-secret", IdempotencyKey: "it-1",
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	key := e.runtimeKey(t)
	e.counters.set(core.UserCounter{RuntimeKey: key, Direction: core.DirectionUplink, Bytes: 1234})
	if err := e.collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("Sample: %v", err)
	}

	var entries, bytes int
	if err := e.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 1 || bytes != 1234 {
		t.Fatalf("ledger = %d rows / %d bytes, want the whole 1234 counted from zero", entries, bytes)
	}
}

// TestContinuousCollectionAcrossTheUserLifecycle: the cursor keeps working
// through further samples and a revoke; revoked users simply stop appearing
// in the snapshots, and history is never recomputed.
func TestContinuousCollectionAcrossTheUserLifecycle(t *testing.T) {
	e := newTrafficEnv(t)

	op, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob",
		Protocol: core.ProtocolTrojan, Secret: "lifecycle-secret", IdempotencyKey: "lc-1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	key := e.runtimeKey(t)

	e.counters.set(core.UserCounter{RuntimeKey: key, Direction: core.DirectionUplink, Bytes: 500})
	if err := e.collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("first Sample: %v", err)
	}
	e.counters.set(core.UserCounter{RuntimeKey: key, Direction: core.DirectionUplink, Bytes: 650})
	if err := e.collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("second Sample: %v", err)
	}

	// Revoke: the user leaves the runtime; the ledger keeps its history.
	if _, err := e.service.Revoke(context.Background(), userIDForCredential(t, e.db, op.CredentialID), user.RevokeRejectNew); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (REMOVE): %v", err)
	}
	e.counters.set()
	if err := e.collector.Sample(context.Background(), "node-1"); err != nil {
		t.Fatalf("Sample after the revoke: %v", err)
	}

	var entries, bytes int
	if err := e.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 2 || bytes != 650 {
		t.Fatalf("ledger = %d rows / %d bytes, want 2 rows / 650 bytes (500 + 150, never recomputed)", entries, bytes)
	}
}

func userIDForCredential(t *testing.T, db *sql.DB, credentialID string) string {
	t.Helper()
	var userID string
	if err := db.QueryRow(`SELECT user_id FROM user_credentials WHERE id = ?`, credentialID).Scan(&userID); err != nil {
		t.Fatalf("read credential user: %v", err)
	}
	return userID
}

// TestSchedulerSamplesAcrossAProcessRestart drives the periodic collection
// through the real collector: a restart opens a new epoch and counts the
// new process counters from zero, and a failed sample records a gap without
// stopping the scheduler.
func TestSchedulerSamplesAcrossAProcessRestart(t *testing.T) {
	e := newTrafficEnv(t)

	op, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "carol",
		Protocol: core.ProtocolTrojan, Secret: "scheduler-secret", IdempotencyKey: "sched-1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	_ = op
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	key := e.runtimeKey(t)

	scheduler, err := traffic.NewScheduler(traffic.SchedulerConfig{
		Sampler: e.collector, NodeID: "node-1", Interval: time.Hour,
		Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	e.counters.set(core.UserCounter{RuntimeKey: key, Direction: core.DirectionUplink, Bytes: 500})
	if err := scheduler.RunOnce(context.Background()); err != nil {
		t.Fatalf("first RunOnce: %v", err)
	}

	// The core restarts: the identity changes and the counter restarts low.
	e.probe.identity = core.CoreProcessIdentity{PID: 43, StartedAt: time.Unix(2000, 0), UptimeSeconds: 1}
	e.counters.set(core.UserCounter{RuntimeKey: key, Direction: core.DirectionUplink, Bytes: 200})
	if err := scheduler.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}

	var entries, bytes int
	if err := e.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 2 || bytes != 700 {
		t.Fatalf("ledger = %d rows / %d bytes, want 500 + 200 from zero in the new epoch", entries, bytes)
	}

	// A failed sample records a gap and does not stop the loop.
	e.counters.fail(core.NewError(core.ErrUnavailable, "QueryStats", "api down"))
	if err := scheduler.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded despite the API failure")
	}
	var gaps int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE reason = 'API_UNAVAILABLE'`).Scan(&gaps); err != nil {
		t.Fatalf("count gaps: %v", err)
	}
	if gaps == 0 {
		t.Fatal("the failed sample recorded no API_UNAVAILABLE gap")
	}
	if err := e.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_bytes),0) FROM usage_ledger`).Scan(&entries, &bytes); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if entries != 2 || bytes != 700 {
		t.Fatalf("ledger = %d rows / %d bytes after the failed sample, want unchanged", entries, bytes)
	}
}
