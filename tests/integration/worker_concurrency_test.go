package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/user"
)

// TestReconcilerDoesNotCreateDriftDuringDeploymentLease proves that a
// deployment transition (holding the node lease) blocks reconciliation: no
// corrective operation is derived from a transient runtime state.
func TestReconcilerDoesNotCreateDriftDuringDeploymentLease(t *testing.T) {
	e := newUserEnv(t)
	if _, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "concurrency-secret", IdempotencyKey: "cc-1",
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "deploying", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if _, err := e.reconciler.ReconcileNode(context.Background(), "node-1"); !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("ReconcileNode error = %v, want %v while a deployment holds the lease", err, coordination.ErrLeaseHeld)
	}
	var operations int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM runtime_user_operations`).Scan(&operations); err != nil {
		t.Fatalf("count operations: %v", err)
	}
	if operations != 1 {
		t.Fatalf("%d operations after a blocked reconcile, want only the create", operations)
	}
	if err := lease.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	// After the deployment finishes, reconciliation is allowed again.
	if _, err := e.reconciler.ReconcileNode(context.Background(), "node-1"); err != nil {
		t.Fatalf("ReconcileNode after release: %v", err)
	}
}

// TestOperationWorkerDoesNotMutateDuringDeploymentLease proves that user
// mutations cannot race a deployment restart: the worker cannot take the
// node lease and leaves the operation untouched.
func TestOperationWorkerDoesNotMutateDuringDeploymentLease(t *testing.T) {
	e := newUserEnv(t)
	if _, err := e.service.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob",
		Protocol: core.ProtocolTrojan, Secret: "concurrency-secret-2", IdempotencyKey: "cc-2",
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "deploying", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("RunOnce error = %v, want %v while a deployment holds the lease", err, coordination.ErrLeaseHeld)
	}
	if e.core.count("trojan-tls") != 0 {
		t.Fatal("the worker mutated the runtime while a deployment held the lease")
	}
	var state string
	if err := e.db.QueryRow(`SELECT state FROM runtime_user_operations`).Scan(&state); err != nil {
		t.Fatalf("read operation: %v", err)
	}
	if state != string(user.OperationStatePending) {
		t.Fatalf("operation state = %s, want PENDING", state)
	}
	if err := lease.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce after release: %v", err)
	}
	if e.core.count("trojan-tls") != 1 {
		t.Fatalf("runtime count = %d after release, want 1", e.core.count("trojan-tls"))
	}
}
