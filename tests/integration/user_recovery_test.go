// Package integration exercises the user mutation path against real SQLite,
// the real coordination lease, the real revision store and checkpointer, with
// an in-memory fake standing in for the Xray gRPC API. No Xray process is
// started: the fake adapter's map plays the role of the runtime state,
// including its loss when "Xray restarts".
package integration

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/user"
)

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

// fakeCore plays the Xray runtime: HandlerService users live only in this
// map, exactly like the real core keeps dynamic users in memory.
type fakeCore struct {
	mu    sync.Mutex
	users map[string][]core.RuntimeUser
}

func newFakeCore() *fakeCore { return &fakeCore{users: map[string][]core.RuntimeUser{}} }

func (f *fakeCore) ListRuntimeUsers(_ context.Context, tag string) ([]core.RuntimeUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.RuntimeUser(nil), f.users[tag]...), nil
}

func (f *fakeCore) AddRuntimeUser(_ context.Context, tag string, u core.RuntimeUser) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, existing := range f.users[tag] {
		if existing.RuntimeKey == u.RuntimeKey {
			f.users[tag][i] = u
			return nil
		}
	}
	f.users[tag] = append(f.users[tag], u)
	return nil
}

func (f *fakeCore) RemoveRuntimeUser(_ context.Context, tag, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	users := f.users[tag]
	for i, existing := range users {
		if existing.RuntimeKey == key {
			f.users[tag] = append(users[:i], users[i+1:]...)
			return nil
		}
	}
	return core.NewError(core.ErrNotFound, "RemoveUser", "not found")
}

// restart wipes the runtime users, exactly like an Xray restart: dynamic
// HandlerService state is gone, the recovery configuration survives.
func (f *fakeCore) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users = map[string][]core.RuntimeUser{}
}

func (f *fakeCore) count(tag string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.users[tag])
}

type env struct {
	db         *sql.DB
	core       *fakeCore
	repo       *user.Repository
	coord      *coordination.Coordinator
	store      *config.Store
	service    *user.Service
	worker     *user.OperationWorker
	reconciler *user.Reconciler
}

// newPipeline rebuilds service, worker and reconciler around a given
// checkpointer, so a test can swap in a rejecting validator.
func (e *env) newPipeline(t *testing.T, checkpointer *config.Checkpointer) {
	t.Helper()
	logger := slog.New(discardHandler{})
	var err error
	e.service, err = user.NewService(user.ServiceConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: deployment.NewRepository(e.db),
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("user.NewService: %v", err)
	}
	e.worker, err = user.NewOperationWorker(user.WorkerConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: deployment.NewRepository(e.db),
		Checkpointer: checkpointer, Adapter: e.core, Logger: logger,
	})
	if err != nil {
		t.Fatalf("user.NewOperationWorker: %v", err)
	}
	e.reconciler, err = user.NewReconciler(user.ReconcilerConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: deployment.NewRepository(e.db),
		Checkpointer: checkpointer, Adapter: e.core, Logger: logger,
	})
	if err != nil {
		t.Fatalf("user.NewReconciler: %v", err)
	}
}

func newUserEnv(t *testing.T) *env {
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
		VALUES ('node-1', 'node-1', 'xray', '127.0.0.1:10085', 'STOPPED', 0, 0)`); err != nil {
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

	cipher, err := secret.NewCipher(make([]byte, 32), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: make([]byte, 32)})
	coord := coordination.NewCoordinator(db)
	coreRuntime := newFakeCore()

	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(dir, "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store:     store,
		Renderer:  fixedRenderer{},
		Validator: acceptingValidator{},
		Logger:    slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}
	e := &env{db: db, core: coreRuntime, repo: repo, coord: coord, store: store}
	e.newPipeline(t, checkpointer)
	return e
}

type fixedRenderer struct{}

func (fixedRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	return core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}, nil
}

type acceptingValidator struct{}

func (acceptingValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	return core.ValidationReport{Valid: true}, nil
}

// TestUserLifecycleConvergesAcrossRestarts drives the full architecture
// contract: checkpoint before mutation, recovery revision on disk, dynamic
// state lost on restart, and reconciliation bringing desired, recovery and
// runtime back together without ever claiming an unobserved state.
func TestUserLifecycleConvergesAcrossRestarts(t *testing.T) {
	e := newUserEnv(t)

	op, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "integration-alice-secret", IdempotencyKey: "it-1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if op.State != user.OperationStatePending {
		t.Fatalf("operation = %+v, want PENDING", op)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if processed == nil || processed.State != user.OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if e.core.count("trojan-tls") != 1 {
		t.Fatalf("runtime holds %d users, want 1", e.core.count("trojan-tls"))
	}
	assertSync(t, e.db, "IN_SYNC", "UNVERIFIABLE")

	// Xray restarts: the dynamic user is gone from the runtime, the recovery
	// revision survives. Reconciliation must rebuild the runtime user.
	e.core.restart()
	if e.core.count("trojan-tls") != 0 {
		t.Fatal("the fake restart did not clear the runtime")
	}
	report, err := e.reconciler.ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	if len(report.Created) == 0 {
		t.Fatal("the reconciler created no corrective operation after the restart")
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce after reconcile: %v", err)
	}
	if e.core.count("trojan-tls") != 1 {
		t.Fatalf("runtime holds %d users after recovery, want 1", e.core.count("trojan-tls"))
	}
	assertSync(t, e.db, "IN_SYNC", "UNVERIFIABLE")
}

// TestConcurrentCreatesSerializeThroughTheLease: two desired writes racing
// for the same node must both commit, each with its own generation, and the
// worker must converge the runtime to both users.
func TestConcurrentCreatesSerializeThroughTheLease(t *testing.T) {
	e := newUserEnv(t)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, req := range []user.CreateRequest{
		{NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice", Protocol: core.ProtocolTrojan, Secret: "alice-secret", IdempotencyKey: "cc-alice"},
		{NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob", Protocol: core.ProtocolTrojan, Secret: "bob-secret", IdempotencyKey: "cc-bob"},
	} {
		wg.Add(1)
		go func(req user.CreateRequest) {
			defer wg.Done()
			if _, err := e.service.Create(context.Background(), req); err != nil {
				errs <- err
			}
		}(req)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Create: %v", err)
	}

	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if generation != 2 {
		t.Fatalf("desired_generation = %d, want exactly 2", generation)
	}

	for i := 0; i < 4; i++ {
		processed, err := e.worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if processed == nil {
			break
		}
	}
	// The superseded ADD of the first user converges through the
	// reconciler: the observed runtime lacks it, so a corrective operation
	// is created and the worker applies it.
	report, err := e.reconciler.ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	if len(report.Created) == 0 {
		t.Fatal("the reconciler created no corrective operation for the superseded user")
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce after reconcile: %v", err)
	}
	if e.core.count("trojan-tls") != 2 {
		t.Fatalf("runtime holds %d users, want both", e.core.count("trojan-tls"))
	}
	assertSync(t, e.db, "IN_SYNC", "UNVERIFIABLE")
}

// TestCheckpointFailureFollowedByRecoveryConverges: an invalid desired state
// blocks the runtime (fail closed) and the operation ends FAILED; once the
// validator accepts again, the reconciler produces a corrective operation
// and the worker converges without any runtime mutation having happened
// earlier.
func TestCheckpointFailureFollowedByRecoveryConverges(t *testing.T) {
	e := newUserEnv(t)

	rejecting, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store:     e.store,
		Renderer:  fixedRenderer{},
		Validator: rejectingValidator{},
		Logger:    slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}
	e.newPipeline(t, rejecting)

	if _, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "integration-alice-secret", IdempotencyKey: "cpf-1",
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, config.ErrValidationFailed) {
		t.Fatalf("RunOnce error = %v, want %v", err, config.ErrValidationFailed)
	}
	if e.core.count("trojan-tls") != 0 {
		t.Fatalf("the runtime holds %d users after a rejected checkpoint, want 0", e.core.count("trojan-tls"))
	}
	var state string
	if err := e.db.QueryRow(`SELECT state FROM runtime_user_operations`).Scan(&state); err != nil {
		t.Fatalf("read operation: %v", err)
	}
	if state != string(user.OperationStateFailed) {
		t.Fatalf("operation state = %s, want FAILED", state)
	}

	// The desired state is fine, the validator was the problem: it accepts
	// again, and the reconcile -> worker path converges.
	accepting, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store:     e.store,
		Renderer:  fixedRenderer{},
		Validator: acceptingValidator{},
		Logger:    slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}
	e.newPipeline(t, accepting)

	report, err := e.reconciler.ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	if len(report.Created) == 0 {
		t.Fatal("the reconciler created no corrective operation")
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if processed == nil || processed.State != user.OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if e.core.count("trojan-tls") != 1 {
		t.Fatalf("runtime holds %d users after convergence, want 1", e.core.count("trojan-tls"))
	}
	assertSync(t, e.db, "IN_SYNC", "UNVERIFIABLE")
}

type rejectingValidator struct{}

func (rejectingValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	return core.ValidationReport{Valid: false, Errors: []string{"rejected for the test"}}, nil
}

func assertSync(t *testing.T, db *sql.DB, wantSync, wantVerified string) {
	t.Helper()
	var syncState, verified string
	if err := db.QueryRow(`SELECT sync_state, credential_verified FROM user_credentials`).Scan(&syncState, &verified); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if syncState != wantSync {
		t.Fatalf("sync_state = %s, want %s", syncState, wantSync)
	}
	if verified != wantVerified {
		t.Fatalf("credential_verified = %s, want %s", verified, wantVerified)
	}
}
