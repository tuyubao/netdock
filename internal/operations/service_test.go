package operations

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/audit"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, desired_generation, observed_generation, created_at_ms, updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',7,6,0,0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	return db
}

type fakeGate struct{ err error }

func (g fakeGate) AssertNodeMutable(context.Context, string) error { return g.err }

type fakeDeployments struct {
	latest *deployment.Deployment
	open   *deployment.Deployment
	err    error
}

func (f fakeDeployments) Latest(context.Context, string) (*deployment.Deployment, error) {
	return f.latest, f.err
}
func (f fakeDeployments) NonTerminal(context.Context, string) (*deployment.Deployment, error) {
	return f.open, f.err
}

type fakeController struct {
	running    bool
	pid        int
	restartErr error
	restarts   int
}

func (c *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: c.running, PID: c.pid}, nil
}
func (c *fakeController) Restart(context.Context) error {
	c.restarts++
	if c.restartErr != nil {
		return c.restartErr
	}
	c.running = true
	if c.pid == 0 {
		c.pid = 100
	}
	return nil
}

type fakeVersion struct {
	version string
	err     error
}

func (v fakeVersion) CoreVersion(context.Context) (string, error) { return v.version, v.err }

type fakeStats struct{ err error }

func (s fakeStats) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{}, s.err
}

type fakeIdentity struct{ identity core.CoreProcessIdentity }

func (i fakeIdentity) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return i.identity, nil
}

type fakeReadiness struct {
	ready  bool
	reason string
}

func (r fakeReadiness) Ready(context.Context) (bool, string) { return r.ready, r.reason }

type fakeReconciler struct {
	report *user.ReconcileReport
	err    error
}

func (r fakeReconciler) ReconcileNode(context.Context, string) (*user.ReconcileReport, error) {
	return r.report, r.err
}

type fakeRetrier struct {
	operation *user.Operation
	err       error
}

func (r fakeRetrier) RetryOperation(context.Context, string) (*user.Operation, error) {
	return r.operation, r.err
}

type env struct {
	db      *sql.DB
	service *Service
	ctl     *fakeController
	audits  *audit.Repository
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testDB(t)
	ctl := &fakeController{running: true, pid: 41}
	audits := audit.NewRepository(db, secret.NewRedactor())
	service, err := NewService(ServiceConfig{
		DB: db, NodeID: "node-1", Coordinator: coordination.NewCoordinator(db),
		Gate: fakeGate{}, Deployments: fakeDeployments{}, Controller: ctl,
		Version: fakeVersion{version: "26.10.21"}, Stats: fakeStats{},
		Identity:   fakeIdentity{identity: core.CoreProcessIdentity{PID: 41, BootID: "boot", StartTicks: 1}},
		Traffic:    traffic.NewRepository(db),
		Reconciler: fakeReconciler{report: &user.ReconcileReport{NodeID: "node-1", Generation: 7, Complete: true}},
		Retrier:    fakeRetrier{operation: &user.Operation{ID: "op-1", State: user.OperationStatePending}},
		Readiness:  fakeReadiness{ready: true},
		Workers: func() []WorkerState {
			return []WorkerState{
				{Name: "traffic_collector", Running: true, Healthy: true},
				{Name: "reconciler", Running: true, Healthy: false, Restarts: 1, LastExit: "ERROR"},
			}
		},
		Audits: audits,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return &env{db: db, service: service, ctl: ctl, audits: audits}
}

func TestManualRestartUsesTheFixedControllerAndReportsObservedState(t *testing.T) {
	e := newEnv(t)
	result, err := e.service.Restart(context.Background(), "")
	if err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if result.Outcome != "COMPLETED" || !result.Running || e.ctl.restarts != 1 {
		t.Fatalf("result = %+v, restarts = %d", result, e.ctl.restarts)
	}
	if result.PreviousPID != 41 || result.ObservedPID != 41 {
		t.Fatalf("pids = %d/%d", result.PreviousPID, result.ObservedPID)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='runtime.restart' AND outcome='SUCCESS'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("restart audit records = %d, want 1", audits)
	}
	lease, err := coordination.NewCoordinator(e.db).Acquire(context.Background(), "node-1",
		coordination.OwnerDeployment, "after-restart", time.Minute)
	if err != nil {
		t.Fatalf("the restart lease was not released: %v", err)
	}
	_ = lease.Release(context.Background())
}

func TestManualRestartNeverClaimsAnUnknownOutcomeAsSuccess(t *testing.T) {
	e := newEnv(t)
	e.service.cfg.Controller = &fakeController{running: true, pid: 41, restartErr: core.NewError(core.ErrDeadlineExceeded, "test", "timeout")}
	result, err := e.service.Restart(context.Background(), "")
	if !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Restart error = %v, want ErrUnavailable", err)
	}
	if result == nil || result.Outcome != "UNKNOWN" {
		t.Fatalf("result = %+v, want UNKNOWN", result)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='runtime.restart' AND outcome='FAILURE'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("failed restart audit records = %d, want 1", audits)
	}
}

func TestManualRestartRejectsDegradedAndBusyNodes(t *testing.T) {
	e := newEnv(t)
	e.service.cfg.Gate = fakeGate{err: core.NewError(core.ErrDegraded, "test", "degraded")}
	if _, err := e.service.Restart(context.Background(), "node-1"); !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("degraded restart error = %v, want ErrDegraded", err)
	}
	if e.ctl.restarts != 0 {
		t.Fatal("a DEGRADED restart reached the controller")
	}
	e.service.cfg.Gate = fakeGate{}
	e.service.cfg.Deployments = fakeDeployments{open: &deployment.Deployment{ID: "dep-open", State: deployment.StateApplying}}
	if _, err := e.service.Restart(context.Background(), "node-1"); !errors.Is(err, deployment.ErrDeploymentInProgress) {
		t.Fatalf("busy restart error = %v, want ErrDeploymentInProgress", err)
	}
	if e.ctl.restarts != 0 {
		t.Fatal("a restart ran during an open deployment")
	}
	if _, err := e.service.Restart(context.Background(), "node-2"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("foreign node restart error = %v, want ErrNotFound", err)
	}
}

func TestReconcileReturnsTheAuthoritativeReport(t *testing.T) {
	e := newEnv(t)
	report, err := e.service.Reconcile(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if report.NodeID != "node-1" || !report.Complete || report.Generation != 7 {
		t.Fatalf("report = %+v", report)
	}
	e.service.cfg.Reconciler = fakeReconciler{err: core.NewError(core.ErrDegraded, "test", "degraded")}
	if _, err := e.service.Reconcile(context.Background(), "node-1"); !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("degraded reconcile error = %v, want ErrDegraded", err)
	}
}

func TestSystemStatusReportsEveryLayerTruthfully(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.Exec(`INSERT INTO core_epochs
		(id, node_id, pid, process_started_ms, reason, integrity_status, anomaly_reason,
		 opened_at_ms, last_sampled_at_ms)
		VALUES ('epoch-1','node-1',41,0,'START','INCOMPLETE','UNGRACEFUL_EXIT',1000,2000)`); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO traffic_gaps
		(id, node_id, core_epoch_id, reason, started_at_ms, details_json, created_at_ms)
		VALUES ('gap-1','node-1','epoch-1','UNGRACEFUL_EXIT',2000,'{}',2000)`); err != nil {
		t.Fatalf("insert gap: %v", err)
	}
	e.service.cfg.Deployments = fakeDeployments{latest: &deployment.Deployment{
		ID: "dep-latest", State: deployment.StateActive, CandidateRevisionID: "rev-1",
	}}
	status, err := e.service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Readiness.Ready || !status.Database.Available || status.Database.SchemaVersion == 0 {
		t.Fatalf("status = %+v", status)
	}
	if !status.Core.Running || status.Core.PID != 41 || status.Core.Version != "26.10.21" ||
		!status.Core.VersionVerified || !status.Core.StatsAvailable {
		t.Fatalf("core = %+v", status.Core)
	}
	if status.Core.Identity == nil || status.Core.Identity.PID != 41 {
		t.Fatalf("identity = %+v", status.Core.Identity)
	}
	if status.Deployment == nil || status.Deployment.State != "ACTIVE" {
		t.Fatalf("deployment = %+v", status.Deployment)
	}
	if status.Traffic.LatestEpoch == nil || status.Traffic.LatestEpoch.Integrity != "INCOMPLETE" ||
		status.Traffic.OpenGaps != 1 {
		t.Fatalf("traffic = %+v", status.Traffic)
	}
	if !status.Traffic.CollectorRunning || !status.Traffic.CollectorHealthy {
		t.Fatalf("collector = %+v", status.Traffic)
	}
	if len(status.Workers) != 2 || status.Workers[1].Name != "reconciler" {
		t.Fatalf("workers = %+v", status.Workers)
	}
	if status.DesiredGeneration != 7 || status.ObservedGeneration != 6 {
		t.Fatalf("generations = %d/%d", status.DesiredGeneration, status.ObservedGeneration)
	}
}

func TestSystemStatusDoesNotFabricateAVersionOrStatsObservation(t *testing.T) {
	e := newEnv(t)
	e.service.cfg.Version = fakeVersion{err: core.NewError(core.ErrUnavailable, "test", "secret binary path /x")}
	e.service.cfg.Stats = fakeStats{err: core.NewError(core.ErrUnavailable, "test", "api down")}
	status, err := e.service.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Core.VersionVerified || status.Core.Version != "" {
		t.Fatalf("version = %q verified=%v", status.Core.Version, status.Core.VersionVerified)
	}
	if status.Core.VersionReason == "" || status.Core.VersionReason == "secret binary path /x" {
		t.Fatalf("version reason = %q", status.Core.VersionReason)
	}
	if status.Core.StatsAvailable || status.Core.StatsReason == "" {
		t.Fatalf("stats = %v/%q", status.Core.StatsAvailable, status.Core.StatsReason)
	}
}

var _ = errors.Is
