package user

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
)

func TestMutationGateBlocksEveryDesiredWrite(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("gate-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	var userID string
	if err := e.db.QueryRow(`SELECT user_id FROM user_credentials WHERE id = ?`, created.CredentialID).Scan(&userID); err != nil {
		t.Fatalf("read user id: %v", err)
	}
	var generationBefore, operationsBefore int
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generationBefore); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM runtime_user_operations`).Scan(&operationsBefore); err != nil {
		t.Fatalf("count operations: %v", err)
	}

	gate := &blockingGate{}
	blocked, err := NewService(ServiceConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: gate,
		Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	calls := []func() error{
		func() error {
			_, err := blocked.Create(context.Background(), CreateRequest{
				NodeID: "node-1", InboundID: "ib-1", DisplayName: "blocked",
				Protocol: core.ProtocolTrojan, Secret: "blocked-secret", IdempotencyKey: "blocked-1",
			})
			return err
		},
		func() error { _, err := blocked.Suspend(context.Background(), userID); return err },
		func() error { _, err := blocked.Resume(context.Background(), userID); return err },
		func() error { _, err := blocked.Revoke(context.Background(), userID, RevokeRejectNew); return err },
		func() error { _, err := blocked.Revoke(context.Background(), userID, RevokeDropAll); return err },
		func() error { _, err := blocked.Rotate(context.Background(), userID, "new-secret"); return err },
	}
	for index, call := range calls {
		if err := call(); !errors.Is(err, core.ErrDegraded) {
			t.Fatalf("mutation %d error = %v, want core.ErrDegraded", index, err)
		}
	}
	if gate.calls != len(calls) {
		t.Fatalf("gate calls = %d, want %d", gate.calls, len(calls))
	}
	var generationAfter, operationsAfter int
	_ = e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generationAfter)
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM runtime_user_operations`).Scan(&operationsAfter)
	if generationAfter != generationBefore || operationsAfter != operationsBefore {
		t.Fatalf("a blocked mutation wrote state: generation %d->%d operations %d->%d",
			generationBefore, generationAfter, operationsBefore, operationsAfter)
	}
}

func TestOperationWorkerAppliesNoRuntimeSideEffectWhenDegraded(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Create(context.Background(), createReq("worker-gate-secret")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	gate := &blockingGate{}
	worker, err := NewOperationWorker(WorkerConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: gate,
		Checkpointer: e.checkpoint, Adapter: e.adapter,
		Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewOperationWorker: %v", err)
	}
	callsBefore := len(e.calls.snapshot())
	if _, err := worker.RunOnce(context.Background()); !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("RunOnce error = %v, want core.ErrDegraded", err)
	}
	if gate.calls != 1 {
		t.Fatalf("gate calls = %d, want 1", gate.calls)
	}
	if got := len(e.calls.snapshot()); got != callsBefore {
		t.Fatalf("worker side effects ran while degraded: %d -> %d calls", callsBefore, got)
	}
	var state string
	if err := e.db.QueryRow(`SELECT state FROM runtime_user_operations LIMIT 1`).Scan(&state); err != nil {
		t.Fatalf("read operation state: %v", err)
	}
	if state != string(OperationStatePending) {
		t.Fatalf("operation state = %s, want the untouched PENDING queue entry", state)
	}
}

func TestReconcilerAppliesNoSideEffectWhenDegraded(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Create(context.Background(), createReq("reconcile-gate-secret")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	gate := &blockingGate{}
	reconciler, err := NewReconciler(ReconcilerConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: gate,
		Checkpointer: e.checkpoint, Adapter: e.adapter,
		Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	callsBefore := len(e.calls.snapshot())
	if _, err := reconciler.ReconcileNode(context.Background(), "node-1"); !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("ReconcileNode error = %v, want core.ErrDegraded", err)
	}
	if gate.calls != 1 {
		t.Fatalf("gate calls = %d, want 1", gate.calls)
	}
	if got := len(e.calls.snapshot()); got != callsBefore {
		t.Fatalf("reconcile side effects ran while degraded: %d -> %d calls", callsBefore, got)
	}
}

// TestReconcileUnderLeaseDoesNotAcquireASecondLease proves the deployment
// composition contract: a caller that already owns the node lease can run a
// reconciliation without conflicting with itself.
func TestReconcileUnderLeaseDoesNotAcquireASecondLease(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Create(context.Background(), createReq("under-lease-secret")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "held-by-test", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lease.Release(context.Background()) }()

	reconciler := newReconciler(t, e)
	report, err := reconciler.ReconcileNodeUnderLease(context.Background(), "node-1", lease)
	if err != nil {
		t.Fatalf("ReconcileNodeUnderLease: %v", err)
	}
	if report == nil || !report.Complete {
		t.Fatalf("report = %+v, want a complete pass", report)
	}
}
