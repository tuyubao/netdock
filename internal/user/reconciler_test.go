package user

import (
	"context"
	"log/slog"
	"testing"

	"netdock/internal/core"
)

func newReconciler(t *testing.T, e *env) *Reconciler {
	t.Helper()
	reconciler, err := NewReconciler(ReconcilerConfig{
		DB: e.db, Repo: e.repo, Coordinator: e.coord, Gate: permissiveGate{},
		Checkpointer: e.checkpoint, Adapter: e.adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	return reconciler
}

// TestReconcileCreatesAddRemoveAndDriftReports covers the difference rules:
// a desired user missing from the runtime gets an ADD, a managed orphan gets
// a REMOVE, an unmanaged user only gets a drift warning, and the checkpoint
// precedes the diffing.
func TestReconcileCreatesAddRemoveAndDriftReports(t *testing.T) {
	e := newEnv(t)

	// Desired: alice (ADD op already pending, runtime empty).
	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Runtime: a managed orphan (has a credential row with desired_present=0)
	// and an unmanaged user outside the nd: namespace.
	if _, err := e.service.Create(context.Background(), CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "orphan",
		Protocol: core.ProtocolTrojan, Secret: "orphan-secret", IdempotencyKey: "create-orphan-1",
	}); err != nil {
		t.Fatalf("second Create: %v", err)
	}
	if err := revokeAllForDisplayName(t, e, "orphan"); err != nil {
		t.Fatalf("revoke orphan: %v", err)
	}
	// The worker supersedes the two stale ADD operations (their generation is
	// older than the current one) and processes the live orphan REMOVE.
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	// Simulate the runtime diverging: the orphan is back (stale Xray state),
	// and an unmanaged user appeared.
	orphanKey := runtimeKeyForDisplayName(t, e, "orphan")
	if err := e.adapter.AddRuntimeUser(context.Background(), "trojan-tls", core.RuntimeUser{
		RuntimeKey: orphanKey, Protocol: core.ProtocolTrojan, Level: 0,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "orphan-secret"},
	}); err != nil {
		t.Fatalf("seed orphan: %v", err)
	}
	if err := e.adapter.AddRuntimeUser(context.Background(), "trojan-tls", core.RuntimeUser{
		RuntimeKey: "manual:someone", Protocol: core.ProtocolTrojan, Level: 0,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "manual-secret"},
	}); err != nil {
		t.Fatalf("seed unmanaged user: %v", err)
	}

	report, err := newReconciler(t, e).ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	if !report.Complete {
		t.Fatal("the reconcile report is incomplete")
	}
	var addOps, removeOps int
	for _, op := range report.Created {
		switch op.Kind {
		case OperationKindAdd:
			addOps++
		case OperationKindRemove:
			removeOps++
		}
	}
	if addOps == 0 {
		t.Fatalf("created operations = %+v, want an ADD for the missing desired user", report.Created)
	}
	if removeOps == 0 {
		t.Fatalf("created operations = %+v, want a REMOVE for the managed orphan", report.Created)
	}
	foundWarning := false
	for _, warning := range report.DriftWarnings {
		if containsAll(warning, "manual:someone") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("drift warnings = %v, want a warning naming the unmanaged user", report.DriftWarnings)
	}
	// The reconciler never removes an unmanaged user.
	for _, op := range report.Created {
		if op.Kind == OperationKindRemove && op.RuntimeKey == "manual:someone" {
			t.Fatal("the reconciler created a REMOVE for the unmanaged user")
		}
	}
	// Reconcile checkpoints before diffing: a recovery revision for the
	// current generation must exist.
	var revisions int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE kind='RECOVERY'`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions == 0 {
		t.Fatal("the reconciler published no recovery checkpoint")
	}
}

// TestReconcileNeverRemovesOnAPartialRuntimeView: without an authoritative
// list, no removal may be computed at all — a partial list is never treated
// as an empty runtime.
func TestReconcileNeverRemovesOnAPartialRuntimeView(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.adapter.errList = core.NewError(core.ErrIncompleteRuntimeView, "ListRuntimeUsers", "partial")

	report, err := newReconciler(t, e).ReconcileNode(context.Background(), "node-1")
	if err == nil {
		t.Fatalf("ReconcileNode succeeded with report %+v, want an error on the incomplete view", report)
	}
	if len(report.Created) != 0 {
		t.Fatalf("created operations = %+v, want none on a partial view", report.Created)
	}
	var operations int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM runtime_user_operations WHERE state IN ('PENDING','RETRYABLE')`).Scan(&operations); err != nil {
		t.Fatalf("count pending operations: %v", err)
	}
	if operations != 1 {
		t.Fatalf("%d pending operations, want only the original create", operations)
	}
}

// TestReconcileCreatesAReplaceForAnObservableMismatch: the protocol is
// observable, so a user present with the wrong protocol gets a REPLACE. The
// secret content itself is not observable and must never produce an
// operation.
func TestReconcileCreatesAReplaceForAnObservableMismatch(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	// Drift the observable protocol of the running user.
	key := runtimeKeyForDisplayName(t, e, "alice")
	if err := e.adapter.AddRuntimeUser(context.Background(), "trojan-tls", core.RuntimeUser{
		RuntimeKey: key, Protocol: core.ProtocolVLESS, Level: 0,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolVLESS, Secret: "alice-secret-1"},
	}); err != nil {
		t.Fatalf("drift protocol: %v", err)
	}

	report, err := newReconciler(t, e).ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	foundReplace := false
	for _, op := range report.Created {
		if op.Kind == OperationKindReplace {
			foundReplace = true
		}
	}
	if !foundReplace {
		t.Fatalf("created operations = %+v, want a REPLACE for the protocol mismatch", report.Created)
	}
}

// TestReconcileReportsCredentialContentAsUnverifiable: the API redacts
// secrets, so content consistency can never be claimed from an observation.
func TestReconcileReportsCredentialContentAsUnverifiable(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	report, err := newReconciler(t, e).ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	if report.CredentialVerification != string(VerifiedUnverifiable) {
		t.Fatalf("CredentialVerification = %q, want UNVERIFIABLE", report.CredentialVerification)
	}
}

func revokeAllForDisplayName(t *testing.T, e *env, displayName string) error {
	t.Helper()
	var userID string
	if err := e.db.QueryRow(`SELECT id FROM users WHERE display_name = ?`, displayName).Scan(&userID); err != nil {
		t.Fatalf("find user %q: %v", displayName, err)
	}
	_, err := e.service.Revoke(context.Background(), userID, RevokeRejectNew)
	return err
}

func runtimeKeyForDisplayName(t *testing.T, e *env, displayName string) string {
	t.Helper()
	var key string
	if err := e.db.QueryRow(`SELECT c.runtime_key FROM user_credentials c
		JOIN users u ON u.id = c.user_id WHERE u.display_name = ?`, displayName).Scan(&key); err != nil {
		t.Fatalf("find runtime key for %q: %v", displayName, err)
	}
	return key
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if !contains(haystack, needle) {
			return false
		}
	}
	return true
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
