package user

import (
	"context"
	"errors"
	"testing"

	"netdock/internal/core"
)

func markFailed(t *testing.T, e *env, operationID string) {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE runtime_user_operations
		SET state='FAILED', attempts=3, error_code='TEST_FAILURE', error_message='simulated'
		WHERE id = ?`, operationID); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE user_credentials SET sync_state='ERROR'
		WHERE id = (SELECT credential_id FROM runtime_user_operations WHERE id = ?)`, operationID); err != nil {
		t.Fatalf("mark credential error: %v", err)
	}
}

func TestRetryOperationRequeuesAFailedOperation(t *testing.T) {
	e := newEnv(t)
	op, err := e.service.Create(context.Background(), createReq("retry-secret-value"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before, err := e.repo.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	markFailed(t, e, op.ID)
	retried, err := e.service.RetryOperation(context.Background(), op.ID)
	if err != nil {
		t.Fatalf("RetryOperation: %v", err)
	}
	if retried.State != OperationStatePending || retried.Attempts != 0 ||
		retried.ErrorCode != "" || retried.ErrorMessage != "" {
		t.Fatalf("retried = %+v", retried)
	}
	after, err := e.repo.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	if before != after {
		t.Fatalf("retry changed the desired generation from %d to %d", before, after)
	}
	var sync string
	if err := e.db.QueryRow(`SELECT sync_state FROM user_credentials
		WHERE id = (SELECT credential_id FROM runtime_user_operations WHERE id = ?)`, op.ID).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != string(SyncPending) {
		t.Fatalf("credential sync_state = %s, want PENDING", sync)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='user.operation.retry' AND outcome='SUCCESS'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("retry audit records = %d, want 1", audits)
	}
}

func TestRetryOperationRejectsStaleOrNonRetryableOperations(t *testing.T) {
	e := newEnv(t)
	firstReq := createReq("retry-secret-one")
	firstReq.IdempotencyKey = "retry-1"
	first, err := e.service.Create(context.Background(), firstReq)
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	secondReq := createReq("retry-secret-two")
	secondReq.IdempotencyKey = "retry-2"
	if _, err := e.service.Create(context.Background(), secondReq); err != nil {
		t.Fatalf("Create second: %v", err)
	}
	markFailed(t, e, first.ID)
	if _, err := e.service.RetryOperation(context.Background(), first.ID); !errors.Is(err, ErrOperationStale) {
		t.Fatalf("stale retry error = %v, want ErrOperationStale", err)
	}
	pendingReq := createReq("retry-secret-three")
	pendingReq.IdempotencyKey = "retry-3"
	pending, err := e.service.Create(context.Background(), pendingReq)
	if err != nil {
		t.Fatalf("Create pending: %v", err)
	}
	if _, err := e.service.RetryOperation(context.Background(), pending.ID); !errors.Is(err, ErrOperationNotRetryable) {
		t.Fatalf("pending retry error = %v, want ErrOperationNotRetryable", err)
	}
	if _, err := e.service.RetryOperation(context.Background(), "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing retry error = %v, want ErrNotFound", err)
	}
}

func TestRetryOperationIsBlockedOnADegradedNode(t *testing.T) {
	e := newEnv(t)
	op, err := e.service.Create(context.Background(), createReq("retry-secret-value"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	markFailed(t, e, op.ID)
	blocked, err := NewService(ServiceConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: &blockingGate{},
		Audits: e.audits,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := blocked.RetryOperation(context.Background(), op.ID); !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("retry on DEGRADED error = %v, want ErrDegraded", err)
	}
	var state string
	if err := e.db.QueryRow(`SELECT state FROM runtime_user_operations WHERE id = ?`, op.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "FAILED" {
		t.Fatalf("operation state = %s after a refused retry, want FAILED", state)
	}
}
