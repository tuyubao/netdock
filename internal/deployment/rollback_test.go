package deployment

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
)

func publishTwo(t *testing.T) (*env, *Deployment, *Deployment) {
	t.Helper()
	e := newEnv(t)
	first, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	if first.State != StateActive {
		t.Fatalf("first state = %s", first.State)
	}
	e.renderer.set(contentC)
	e.bumpGeneration(t)
	second, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("second Publish: %v", err)
	}
	if second.State != StateActive {
		t.Fatalf("second state = %s", second.State)
	}
	return e, first, second
}

func TestRollbackToASelectedReleaseCreatesAControlledDeployment(t *testing.T) {
	e, first, second := publishTwo(t)
	restarts := e.ctl.restartCount()
	dep, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	})
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("rollback state = %s, want ACTIVE (%s)", dep.State, dep.ErrorCode)
	}
	if dep.ID == second.ID || dep.CandidateRevisionID != first.CandidateRevisionID {
		t.Fatalf("rollback deployment = %+v", dep)
	}
	if dep.PreviousRevisionID != second.CandidateRevisionID {
		t.Fatalf("previous revision = %q, want %q", dep.PreviousRevisionID, second.CandidateRevisionID)
	}
	if got := e.activeContent(t); got != contentA {
		t.Fatalf("active content = %q, want the selected revision", got)
	}
	if e.ctl.restartCount() <= restarts {
		t.Fatal("the rollback deployment did not restart the core")
	}
	firstRevision, err := e.store.FindRevision(context.Background(), first.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision(first): %v", err)
	}
	secondRevision, err := e.store.FindRevision(context.Background(), second.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision(second): %v", err)
	}
	if firstRevision.State != config.StateActive || secondRevision.State != config.StateSuperseded {
		t.Fatalf("revision states = %s/%s, want ACTIVE/SUPERSEDED", firstRevision.State, secondRevision.State)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action='deployment.rollback'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits == 0 {
		t.Fatal("the rollback left no audit record")
	}
	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='deployment.rollback' ORDER BY created_at_ms DESC LIMIT 1`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if contains(details, firstRevision.ContentPath) || contains(details, "nd:a") {
		t.Fatalf("the rollback audit leaks content or paths: %s", details)
	}
}

func TestRollbackRejectsAnActiveRevisionAndNonReleaseRevisions(t *testing.T) {
	e, first, _ := publishTwo(t)
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	}); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	}); !errors.Is(err, ErrRollbackToActive) {
		t.Fatalf("second rollback error = %v, want ErrRollbackToActive", err)
	}

	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerCheckpoint, "rollback-test", time.Minute)
	if err != nil {
		t.Fatalf("acquire lease: %v", err)
	}
	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRecovery, Content: []byte(contentA),
	})
	if err != nil {
		t.Fatalf("Prepare recovery: %v", err)
	}
	recovery, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	_ = lease.Release(context.Background())
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: recovery.ID,
	}); !errors.Is(err, ErrInvalidRollbackRevision) {
		t.Fatalf("recovery rollback error = %v, want ErrInvalidRollbackRevision", err)
	}
}

func TestRollbackRejectsACrossNodeRevision(t *testing.T) {
	e, _, _ := publishTwo(t)
	if _, err := e.db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-2','node-2','xray','127.0.0.1:10085','STOPPED',0,0)`); err != nil {
		t.Fatalf("insert node-2: %v", err)
	}
	lease, err := e.coord.Acquire(context.Background(), "node-2", coordination.OwnerCheckpoint, "other-node", time.Minute)
	if err != nil {
		t.Fatalf("acquire node-2 lease: %v", err)
	}
	defer func() { _ = lease.Release(context.Background()) }()
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-2", Generation: 0, Kind: config.KindRelease, Content: []byte(contentA),
	})
	if err != nil {
		t.Fatalf("Prepare node-2: %v", err)
	}
	foreign, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: foreign.ID,
	}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("cross-node rollback error = %v, want ErrNotFound", err)
	}
}

func TestRollbackRejectsTamperedRevisionContentWithoutTouchingTheActiveFile(t *testing.T) {
	e, first, _ := publishTwo(t)
	revision, err := e.store.FindRevision(context.Background(), first.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision: %v", err)
	}
	if err := os.WriteFile(revision.ContentPath, []byte(`{"inbounds":[]}`), 0o600); err != nil {
		t.Fatalf("tamper revision: %v", err)
	}
	restarts := e.ctl.restartCount()
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: revision.ID,
	}); err == nil {
		t.Fatal("Rollback accepted tampered content")
	}
	if e.activeContent(t) != contentC {
		t.Fatal("the tampered rollback changed the active file")
	}
	if e.ctl.restartCount() != restarts {
		t.Fatal("the tampered rollback restarted the core")
	}
}

func TestRollbackValidationFailureLeavesTheActiveConfiguration(t *testing.T) {
	e, first, _ := publishTwo(t)
	e.validator.valid = false
	dep, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	})
	if err == nil {
		t.Fatal("Rollback accepted a rejected revision")
	}
	if dep == nil || dep.State != StateRejected {
		t.Fatalf("deployment = %+v, want REJECTED", dep)
	}
	if e.activeContent(t) != contentC {
		t.Fatal("a rejected rollback changed the active file")
	}
}

func TestRollbackHealthFailureRestoresThePreviousActiveRevision(t *testing.T) {
	e, first, second := publishTwo(t)
	e.health.push(unhealthy())
	dep, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	})
	if err == nil {
		t.Fatal("Rollback ignored a failed health check")
	}
	if dep == nil || dep.State != StateRolledBack {
		t.Fatalf("deployment = %+v, want ROLLED_BACK", dep)
	}
	if e.activeContent(t) != contentC {
		t.Fatal("the failed rollback did not restore the previous active content")
	}
	restored, err := e.store.FindRevision(context.Background(), second.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision(second): %v", err)
	}
	if restored.State != config.StateActive {
		t.Fatalf("restored revision state = %s, want ACTIVE", restored.State)
	}
}

func TestRollbackIsBlockedByAnOpenDeployment(t *testing.T) {
	e, first, _ := publishTwo(t)
	if _, err := e.db.Exec(`INSERT INTO deployments
		(id, node_id, candidate_revision_id, fencing_token, state, started_at_ms)
		VALUES ('dep-open','node-1',?,0,'VALIDATING',0)`, first.CandidateRevisionID); err != nil {
		t.Fatalf("open deployment fixture: %v", err)
	}
	if _, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	}); !errors.Is(err, ErrDeploymentInProgress) {
		t.Fatalf("rollback with an open deployment error = %v, want ErrDeploymentInProgress", err)
	}
}

func TestRollbackResolvesADegradedNode(t *testing.T) {
	e, first, _ := publishTwo(t)
	if _, err := e.db.Exec(`INSERT INTO deployments
		(id, node_id, candidate_revision_id, state, started_at_ms)
		SELECT 'dep-degraded','node-1', candidate_revision_id, 'DEGRADED',
		       (SELECT COALESCE(MAX(started_at_ms),0)+1 FROM deployments)
		FROM deployments WHERE id = ?`, first.ID); err != nil {
		t.Fatalf("insert DEGRADED deployment: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	dep, err := e.service.Rollback(context.Background(), RollbackRequest{
		NodeID: "node-1", RevisionID: first.CandidateRevisionID,
	})
	if err != nil {
		t.Fatalf("Rollback on DEGRADED: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE", dep.State)
	}
	latest, err := e.repo.Latest(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if latest.State != StateActive {
		t.Fatalf("latest deployment = %s, want ACTIVE", latest.State)
	}
}
