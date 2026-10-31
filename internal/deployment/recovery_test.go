package deployment

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/config"
	"netdock/internal/coordination"
)

// createOpenDeployment persists a nonterminal deployment and optionally
// publishes its candidate, simulating a crash at the requested boundary.
func createOpenDeployment(t *testing.T, e *env, state State, content string, publishCandidate bool) *Deployment {
	t.Helper()
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "crash-"+ulid.Make().String(), time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lease.Release(context.Background()) }()

	generation, err := e.users.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRelease, Content: []byte(content),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	dep := &Deployment{
		ID: ulid.Make().String(), NodeID: "node-1",
		CandidateRevisionID: revision.ID, State: state,
	}
	if err := e.repo.Create(context.Background(), lease, dep, generation); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if publishCandidate {
		if _, _, err := e.store.ActivatePreparedRevision(context.Background(), lease, revision.ID, prepared); err != nil {
			t.Fatalf("ActivatePreparedRevision: %v", err)
		}
	}
	return dep
}

func TestRecoverCompletesAnAlreadyPublishedCandidate(t *testing.T) {
	e := newEnv(t)
	dep := createOpenDeployment(t, e, StateApplying, contentB, true)

	recovered, err := e.service.Recover(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if recovered == nil || recovered.ID != dep.ID || recovered.State != StateActive {
		t.Fatalf("recovered = %+v, want the deployment ACTIVE", recovered)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active content = %q, want the published candidate", got)
	}
	if e.ctl.restartCount() == 0 {
		t.Fatal("recovery did not re-dispatch the restart")
	}
	revision, err := e.store.FindRevision(context.Background(), dep.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision: %v", err)
	}
	if revision.State != config.StateActive {
		t.Fatalf("revision state = %s, want ACTIVE after recovery", revision.State)
	}
}

func TestRecoverCrashBeforeApplyRejects(t *testing.T) {
	e := newEnv(t)
	dep := createOpenDeployment(t, e, StateValidating, contentB, false)

	recovered, err := e.service.Recover(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if recovered.State != StateRejected {
		t.Fatalf("state = %s, want REJECTED", recovered.State)
	}
	if e.ctl.restartCount() != 0 {
		t.Fatal("a crash before apply triggered a restart")
	}
	if _, err := os.Stat(e.store.ActivePath("node-1")); !os.IsNotExist(err) {
		t.Fatal("recovery published a file for a rejected deployment")
	}
	_ = dep
}

func TestRecoverUnknownActiveContentDegradesWithoutOverwrite(t *testing.T) {
	e := newEnv(t)
	createOpenDeployment(t, e, StateApplying, contentB, true)
	if err := os.WriteFile(e.store.CurrentRuntimePath(), []byte("unknown-content"), 0o600); err != nil {
		t.Fatalf("overwrite active file: %v", err)
	}
	if _, err := e.service.Recover(context.Background(), "node-1"); err == nil {
		t.Fatal("Recover succeeded with an unknown active configuration")
	}
	var state string
	if err := e.db.QueryRow(`SELECT state FROM deployments`).Scan(&state); err != nil {
		t.Fatalf("read deployment: %v", err)
	}
	if state != "DEGRADED" {
		t.Fatalf("state = %s, want DEGRADED", state)
	}
	runtime, err := os.ReadFile(e.store.CurrentRuntimePath())
	if err != nil {
		t.Fatalf("read runtime: %v", err)
	}
	if string(runtime) != "unknown-content" {
		t.Fatalf("runtime content = %q, want the tampered file untouched", runtime)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active archive = %q, want it unchanged by the runtime conflict", got)
	}
}

func TestRecoverCompletesARollback(t *testing.T) {
	e := newEnv(t)
	first, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	e.bumpGeneration(t)

	// A crash left the deployment in ROLLING_BACK while the active file is
	// still the previous (verified) revision.
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "crash-rollback", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	generation, err := e.users.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRelease, Content: []byte(contentB),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	dep := &Deployment{
		ID: ulid.Make().String(), NodeID: "node-1", CandidateRevisionID: revision.ID,
		PreviousRevisionID: first.CandidateRevisionID, State: StateRollingBack,
	}
	if err := e.repo.Create(context.Background(), lease, dep, generation); err != nil {
		t.Fatalf("Create: %v", err)
	}
	_ = lease.Release(context.Background())

	recovered, err := e.service.Recover(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if recovered.State != StateRolledBack {
		t.Fatalf("state = %s, want ROLLED_BACK", recovered.State)
	}
	if got := e.activeContent(t); got != contentA {
		t.Fatalf("active content = %q, want the previous revision", got)
	}
}
