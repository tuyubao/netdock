package integration

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/bootstrap"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/health"
	"netdock/internal/secret"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

type startupRenderer struct{}

func (startupRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	return core.RenderedConfig{Content: []byte(`{"inbounds":[]}`), Digest: "digest"}, nil
}

type startupValidator struct{}

func (startupValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	return core.ValidationReport{Valid: true}, nil
}

type startupHealth struct{}

func (startupHealth) Check(context.Context, health.DeploymentContext) health.HealthReport {
	return health.HealthReport{Healthy: true}
}

type startupController struct{}

func (startupController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true, PID: 4242}, nil
}
func (startupController) Restart(context.Context) error { return nil }

type startupIdentity struct{}

func (startupIdentity) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return core.CoreProcessIdentity{PID: 4242, BootID: "boot", StartTicks: 1, StartedAt: time.Unix(1, 0)}, nil
}

type startupEpochs struct{}

func (startupEpochs) Observe(context.Context, string, core.CoreProcessIdentity, bool, bool) (*traffic.Epoch, error) {
	return &traffic.Epoch{ID: "epoch"}, nil
}

// TestStartupRecoveryCompletesADeploymentBeforeHTTP proves the ordering
// requirement with real SQLite and the real revision store: a nonterminal
// deployment is recovered and verified before the management listener opens.
func TestStartupRecoveryCompletesADeploymentBeforeHTTP(t *testing.T) {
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
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	users := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(dir, "config")})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	coord := coordination.NewCoordinator(db)
	service, err := deployment.NewService(deployment.ServiceConfig{
		DB: db, Store: store, Renderer: startupRenderer{}, Validator: startupValidator{},
		Coordinator: coord, Users: users, Health: startupHealth{}, Controller: startupController{},
		Identity: startupIdentity{}, Epochs: startupEpochs{},
	})
	if err != nil {
		t.Fatalf("deployment.NewService: %v", err)
	}

	// A crash left a published candidate in APPLYING.
	lease, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "crash", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	d, err := users.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	prepared, err := store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: d, Kind: config.KindRelease, Content: []byte(`{"inbounds":[]}`),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	dep := &deployment.Deployment{
		ID: ulid.Make().String(), NodeID: "node-1", CandidateRevisionID: revision.ID,
		State: deployment.StateApplying,
	}
	if err := deployment.NewRepository(db).Create(context.Background(), lease, dep, d); err != nil {
		t.Fatalf("Create deployment: %v", err)
	}
	if _, _, err := store.ActivatePreparedRevision(context.Background(), lease, revision.ID, prepared); err != nil {
		t.Fatalf("ActivatePreparedRevision: %v", err)
	}
	_ = lease.Release(context.Background())

	state := bootstrap.NewStartupState()
	var order []string
	record := func(name string) { order = append(order, name) }
	steps := bootstrap.StartupSteps{
		Migrate:   func(context.Context) error { record("migrate"); return nil },
		OpenStore: func(context.Context) error { record("open_store"); return nil },
		RecoverDeployments: func(ctx context.Context) error {
			record("recover_deployments")
			_, err := service.Recover(ctx, "node-1")
			return err
		},
		ObserveCore:    func(context.Context) error { record("observe_core"); return nil },
		Checkpoint:     func(context.Context) error { record("checkpoint"); return nil },
		ReconcileUsers: func(context.Context) error { record("reconcile_users"); return nil },
		StartWorkers:   func(context.Context) error { record("start_workers"); return nil },
		StartHTTP: func(context.Context) error {
			var state string
			if err := db.QueryRow(`SELECT state FROM deployments WHERE id = ?`, dep.ID).Scan(&state); err != nil {
				return err
			}
			if state != "ACTIVE" {
				t.Fatalf("deployment state at HTTP start = %s, want ACTIVE", state)
			}
			record("start_http")
			return nil
		},
	}
	if err := bootstrap.RunStartup(context.Background(), steps, state, nil); err != nil {
		t.Fatalf("RunStartup: %v", err)
	}
	want := "migrate,open_store,recover_deployments,observe_core,checkpoint,reconcile_users,start_workers,start_http"
	if got := join(order); got != want {
		t.Fatalf("startup order = %s, want %s", got, want)
	}
}

func join(values []string) string {
	out := ""
	for i, value := range values {
		if i > 0 {
			out += ","
		}
		out += value
	}
	return out
}

var _ = sql.ErrNoRows
