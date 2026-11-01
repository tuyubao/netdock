package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/operations"
	"netdock/internal/user"
)

type fakeOperator struct {
	restartResult *operations.RestartResult
	restartErr    error
	reconcile     *user.ReconcileReport
	reconcileErr  error
	retried       *user.Operation
	retryErr      error
	restartNode   string
	retryID       string
	restartCalls  int
}

func (f *fakeOperator) Restart(_ context.Context, nodeID string) (*operations.RestartResult, error) {
	f.restartCalls++
	f.restartNode = nodeID
	return f.restartResult, f.restartErr
}

func TestManualRestartReplaysAnIdempotentResponse(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	e.operator.restartResult = &operations.RestartResult{NodeID: "node-1", ObservedPID: 11, Running: true, Outcome: "COMPLETED"}
	do := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runtime/restart", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", login.csrf)
		req.Header.Set("Idempotency-Key", "restart-once")
		req.AddCookie(login.cookie)
		response := httptest.NewRecorder()
		e.engine.ServeHTTP(response, req)
		return response
	}
	first := do(`{"node_id":"node-1"}`)
	second := do(`{"node_id":"node-1"}`)
	if first.Code != http.StatusOK || second.Code != first.Code || second.Body.String() != first.Body.String() {
		t.Fatalf("responses: first=%d %s second=%d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	if e.operator.restartCalls != 1 || second.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("restart calls=%d replay=%q", e.operator.restartCalls, second.Header().Get("Idempotency-Replayed"))
	}
	conflict := do(`{"node_id":"another-node"}`)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("different request status=%d body=%s", conflict.Code, conflict.Body.String())
	}
}
func (f *fakeOperator) Reconcile(context.Context, string) (*user.ReconcileReport, error) {
	return f.reconcile, f.reconcileErr
}
func (f *fakeOperator) RetryOperation(_ context.Context, id string) (*user.Operation, error) {
	f.retryID = id
	return f.retried, f.retryErr
}

type fakeSystem struct {
	status  *operations.SystemStatus
	workers []operations.WorkerState
	err     error
}

func (f *fakeSystem) Status(context.Context) (*operations.SystemStatus, error) {
	return f.status, f.err
}
func (f *fakeSystem) Workers(context.Context) ([]operations.WorkerState, error) {
	return f.workers, f.err
}

func TestManualRestartEndpointIsBoundedAndTruthful(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	e.operator.restartResult = &operations.RestartResult{
		NodeID: "node-1", PreviousPID: 10, ObservedPID: 11, Running: true, Outcome: "COMPLETED",
	}
	response := e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("restart status = %d, body = %s", response.Code, response.Body.String())
	}
	var result operations.RestartResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("parse restart: %v", err)
	}
	if result.Outcome != "COMPLETED" || !result.Running || e.operator.restartNode != "node-1" {
		t.Fatalf("result = %+v", result)
	}
	if response := e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1","command":"systemctl restart xray"}`), login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("smuggled restart status = %d, want 400", response.Code)
	}

	e.operator.restartResult = &operations.RestartResult{NodeID: "node-1", Outcome: "UNKNOWN", FencingToken: 4}
	e.operator.restartErr = core.NewError(core.ErrUnavailable, "test", "unknown")
	response = e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unknown restart status = %d, want 503", response.Code)
	}
	if strings.Contains(response.Body.String(), `"outcome":"COMPLETED"`) ||
		!strings.Contains(response.Body.String(), `"outcome":"UNKNOWN"`) {
		t.Fatalf("unknown restart body = %s", response.Body.String())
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

func TestReconcileEndpointReturnsTheAuthoritativeReport(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	e.operator.reconcile = &user.ReconcileReport{
		NodeID: "node-1", Generation: 3, Complete: true, CredentialVerification: "UNVERIFIABLE",
		Created: []*user.Operation{{ID: "op-1", Kind: user.OperationKindAdd, State: user.OperationStatePending}},
	}
	response := e.do(t, http.MethodPost, "/api/v1/runtime/reconcile",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("reconcile status = %d, body = %s", response.Code, response.Body.String())
	}
	var report struct {
		Complete   bool  `json:"complete"`
		Generation int64 `json:"generation"`
		Created    []struct {
			ID string `json:"id"`
		} `json:"created"`
		Verification string `json:"credential_verification"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatalf("parse reconcile: %v", err)
	}
	if !report.Complete || report.Generation != 3 || len(report.Created) != 1 ||
		report.Verification != "UNVERIFIABLE" {
		t.Fatalf("report = %+v", report)
	}

	e.operator.reconcile = nil
	e.operator.reconcileErr = core.NewError(core.ErrDegraded, "test", "degraded")
	response = e.do(t, http.MethodPost, "/api/v1/runtime/reconcile",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "DEGRADED") {
		t.Fatalf("degraded reconcile status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestRetryEndpointRequeuesOnlyRetryableOperations(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	e.operator.retried = &user.Operation{
		ID: "op-1", Kind: user.OperationKindAdd, State: user.OperationStatePending, TargetGeneration: 4,
	}
	response := e.do(t, http.MethodPost, "/api/v1/operations/op-1/retry", nil, login.cookie, login.csrf)
	if response.Code != http.StatusAccepted {
		t.Fatalf("retry status = %d, body = %s", response.Code, response.Body.String())
	}
	var operation struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
		t.Fatalf("parse operation: %v", err)
	}
	if operation.ID != "op-1" || operation.State != "PENDING" || e.operator.retryID != "op-1" {
		t.Fatalf("operation = %+v, retryID = %q", operation, e.operator.retryID)
	}
	e.operator.retried = nil
	e.operator.retryErr = user.ErrOperationStale
	response = e.do(t, http.MethodPost, "/api/v1/operations/op-1/retry", nil, login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "OPERATION_STALE") {
		t.Fatalf("stale retry status = %d, body = %s", response.Code, response.Body.String())
	}
	e.operator.retryErr = user.ErrOperationNotRetryable
	response = e.do(t, http.MethodPost, "/api/v1/operations/op-1/retry", nil, login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "OPERATION_NOT_RETRYABLE") {
		t.Fatalf("not-retryable status = %d, body = %s", response.Code, response.Body.String())
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='operation.retry' AND outcome='SUCCESS'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("retry audit records = %d, want 1", audits)
	}
}

func TestSystemAndWorkerStatusEndpoints(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	e.system.status = &operations.SystemStatus{
		NodeID: "node-1", DesiredGeneration: 5, ObservedGeneration: 4,
		Readiness: operations.ReadyState{Ready: false, Reason: "the core is down"},
		Database:  operations.DatabaseState{Available: true, SchemaVersion: 5},
		Core:      operations.CoreState{Running: false, VersionVerified: false, VersionReason: "unobservable"},
		Traffic:   operations.TrafficState{CollectorRunning: false, CollectorHealthy: false, OpenGaps: 2},
		Workers:   []operations.WorkerState{{Name: "traffic_collector", Running: false}},
	}
	e.system.workers = e.system.status.Workers
	response := e.do(t, http.MethodGet, "/api/v1/system/status", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var status operations.SystemStatus
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatalf("parse status: %v", err)
	}
	if status.Readiness.Ready || status.Core.Running || !status.Database.Available ||
		status.Traffic.OpenGaps != 2 || len(status.Workers) != 1 {
		t.Fatalf("status = %+v", status)
	}
	response = e.do(t, http.MethodGet, "/api/v1/workers", nil, login.cookie, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "traffic_collector") {
		t.Fatalf("workers status = %d, body = %s", response.Code, response.Body.String())
	}

	e.system.err = errors.New("boom")
	response = e.do(t, http.MethodGet, "/api/v1/system/status", nil, login.cookie, "")
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "boom") {
		t.Fatalf("failed status = %d, body = %s", response.Code, response.Body.String())
	}
}

var _ = deployment.StateActive
