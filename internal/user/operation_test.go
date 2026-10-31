package user

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
)

// TestWorkerAppliesADDInTheFencedOrder pins the architecture sequence for a
// create: checkpoint before the runtime mutation, a fresh authoritative read
// before the terminal CAS, and IN_SYNC only after all of them succeeded.
func TestWorkerAppliesADDInTheFencedOrder(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want a SUCCEEDED operation", processed)
	}

	calls := e.calls.snapshot()
	want := []string{"render", "validate", "add_user", "list_users"}
	if len(calls) != len(want) {
		t.Fatalf("call order = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call order = %v, want %v (checkpoint must precede the runtime mutation)", calls, want)
		}
	}

	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
	if e.adapter.count("trojan-tls") != 1 {
		t.Fatalf("the adapter holds %d users, want 1", e.adapter.count("trojan-tls"))
	}
	// The checkpoint must have published a recovery revision at the
	// operation's generation before the mutation ran.
	var revisions int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 1 {
		t.Fatalf("%d recovery revisions, want 1", revisions)
	}
}

// TestWorkerAppliesREMOVEAndRevokes covers the default removal policy:
// REJECT_NEW through HandlerService, business state REVOKED only after the
// observed absence.
func TestWorkerAppliesREMOVEAndRevokes(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	if _, err := e.service.Revoke(context.Background(), credentialUserID(t, e.db, op.CredentialID), RevokeRejectNew); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (REMOVE): %v", err)
	}
	if processed == nil || processed.Kind != OperationKindRemove || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want a SUCCEEDED REMOVE", processed)
	}

	calls := e.calls.snapshot()
	last := calls[len(calls)-2:]
	if len(last) != 2 || last[0] != "remove_user" || last[1] != "list_users" {
		t.Fatalf("final calls = %v, want [remove_user list_users]", last)
	}
	if e.adapter.count("trojan-tls") != 0 {
		t.Fatalf("the adapter still holds %d users after the revoke", e.adapter.count("trojan-tls"))
	}
	var status string
	if err := e.db.QueryRow(`SELECT status FROM users`).Scan(&status); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "REVOKED" {
		t.Fatalf("user status = %s, want REVOKED after the observed removal", status)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(false))
}

// TestWorkerAppliesREPLACE covers rotation: the old credential is removed
// and the new one added, with a checkpoint that already carries the new
// material.
func TestWorkerAppliesREPLACE(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("old-secret"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	if _, err := e.service.Rotate(context.Background(), credentialUserID(t, e.db, op.CredentialID), "new-secret"); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (REPLACE): %v", err)
	}
	if processed == nil || processed.Kind != OperationKindReplace || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want a SUCCEEDED REPLACE", processed)
	}

	users, err := e.adapter.ListRuntimeUsers(context.Background(), "trojan-tls")
	if err != nil {
		t.Fatalf("ListRuntimeUsers: %v", err)
	}
	if len(users) != 1 || users[0].Credential.Secret != "new-secret" {
		t.Fatalf("adapter users = %+v, want exactly the rotated credential", users)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerTreatsAlreadyExistsAsCandidateSuccess covers the crash window
// where AddUser succeeded but the terminal CAS never ran. The worker must
// require a fresh authoritative read, not blindly succeed on the gRPC error.
func TestWorkerTreatsAlreadyExistsAsCandidateSuccess(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Simulate the crash window: the user is already in the runtime (the
	// previous attempt applied it), and the API answers the repeated
	// AddUser with already-exists.
	key := runtimeKeyForDisplayName(t, e, "alice")
	if err := e.adapter.AddRuntimeUser(context.Background(), "trojan-tls", core.RuntimeUser{
		RuntimeKey: key, Protocol: core.ProtocolTrojan, Level: 0,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "alice-secret-1"},
	}); err != nil {
		t.Fatalf("seed runtime user: %v", err)
	}
	e.adapter.errAdd = core.NewError(core.ErrAlreadyExists, "AddUser", "already exists")
	defer func() { e.adapter.errAdd = nil }()

	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	calls := e.calls.snapshot()
	if len(calls) < 4 || calls[len(calls)-1] != "list_users" {
		t.Fatalf("calls = %v, want a fresh authoritative read after already-exists", calls)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerTreatsNotFoundOnRemoveAsCandidateSuccess is the REMOVE twin of
// the already-exists window.
func TestWorkerTreatsNotFoundOnRemoveAsCandidateSuccess(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	e.adapter.clear() // the runtime lost the user before the revoke op ran
	if _, err := e.service.Revoke(context.Background(), credentialUserID(t, e.db, op.CredentialID), RevokeRejectNew); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	e.adapter.errRemove = core.NewError(core.ErrNotFound, "RemoveUser", "not found")
	defer func() { e.adapter.errRemove = nil }()

	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (REMOVE): %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(false))
}

// TestWorkerKeepsTheOperationRetryableWhenTheAPIIsUnavailable covers the
// unknown-execution-result rule: a timeout says nothing about whether the
// mutation reached the core, so the operation must stay recoverable and the
// credential must not claim IN_SYNC.
func TestWorkerKeepsTheOperationRetryableWhenTheAPIIsUnavailable(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.adapter.errAdd = core.NewError(core.ErrDeadlineExceeded, "AddUser", "timeout")

	if _, err := e.worker.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded despite the API timeout")
	}
	assertOperationState(t, e.db, OperationStateRetryable)
	assertCredentialSync(t, e.db, "DRIFTED", "", nil)

	// The API recovers; a retry must converge instead of duplicating or
	// dropping the user.
	forceRetryNow(t, e.db)
	e.adapter.errAdd = nil
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED after the retry", processed)
	}
	if e.adapter.count("trojan-tls") != 1 {
		t.Fatalf("the adapter holds %d users, want exactly 1 (no duplicates)", e.adapter.count("trojan-tls"))
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerNeverClaimsInSyncOnAnIncompleteObservation: a partial runtime
// view must never authorize the terminal transition.
func TestWorkerNeverClaimsInSyncOnAnIncompleteObservation(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.adapter.errList = core.NewError(core.ErrIncompleteRuntimeView, "ListRuntimeUsers", "partial response")

	if _, err := e.worker.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded despite the incomplete runtime view")
	}
	assertOperationState(t, e.db, OperationStateRetryable)
	assertCredentialSync(t, e.db, "DRIFTED", "", nil)

	forceRetryNow(t, e.db)
	e.adapter.errList = nil
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerFailsTheOperationWhenTheCheckpointIsRejected: an invalid desired
// state must never reach the runtime, and the operation must end in FAILED
// so the operator knows the desired state itself is wrong.
func TestWorkerFailsTheOperationWhenTheCheckpointIsRejected(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	rejecting := &fakeValidator{calls: e.calls, report: core.ValidationReport{Valid: false, Errors: []string{"bad configuration"}}}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: e.store, Renderer: e.renderer, Validator: rejecting, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}
	worker := mustWorker(t, e.db, e.repo, e.coord, checkpointer, e.adapter)

	_, err = worker.RunOnce(context.Background())
	if !errors.Is(err, config.ErrValidationFailed) {
		t.Fatalf("RunOnce error = %v, want %v", err, config.ErrValidationFailed)
	}
	assertOperationState(t, e.db, OperationStateFailed)
	assertCredentialSync(t, e.db, "ERROR", "", nil)
	for _, call := range e.calls.snapshot() {
		if call == "add_user" || call == "remove_user" {
			t.Fatalf("calls = %v: the runtime was mutated for a rejected checkpoint", e.calls.snapshot())
		}
	}
	var revisions int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 0 {
		t.Fatalf("%d revisions were published for a rejected candidate", revisions)
	}
}

// TestWorkerSupersedesOperationsOfOldGenerations: every desired write bumps
// the generation, so an operation rendered at an older generation is stale.
// It must be marked SUPERSEDED without any side effect, and the newest
// operation covers the full desired state (both users) in one checkpoint.
func TestWorkerSupersedesOperationsOfOldGenerations(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if _, err := e.service.Create(context.Background(), CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob",
		Protocol: core.ProtocolTrojan, Secret: "bob-secret-1", IdempotencyKey: "create-bob-1",
	}); err != nil {
		t.Fatalf("second Create: %v", err)
	}

	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if processed == nil || processed.TargetGeneration != 2 {
		t.Fatalf("processed = %+v, want the generation-2 operation", processed)
	}

	var states []string
	rows, err := e.db.Query(`SELECT state FROM runtime_user_operations ORDER BY target_generation`)
	if err != nil {
		t.Fatalf("read operations: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatalf("scan: %v", err)
		}
		states = append(states, state)
	}
	if len(states) != 2 || states[0] != string(OperationStateSuperseded) || states[1] != string(OperationStateSucceeded) {
		t.Fatalf("operation states = %v, want [SUPERSEDED SUCCEEDED]", states)
	}
	// The generation-2 checkpoint carries the whole desired state, but the
	// operation only mutates its own user. The superseded ADD of the first
	// user converges through the reconciler: the observed runtime lacks it,
	// so the reconciler creates a corrective operation.
	if e.adapter.count("trojan-tls") != 1 {
		t.Fatalf("the adapter holds %d users after the worker run, want 1", e.adapter.count("trojan-tls"))
	}
	report, err := newReconciler(t, e).ReconcileNode(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	var adds int
	for _, op := range report.Created {
		if op.Kind == OperationKindAdd {
			adds++
		}
	}
	if adds != 1 {
		t.Fatalf("created operations = %+v, want one corrective ADD", report.Created)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce after reconcile: %v", err)
	}
	if e.adapter.count("trojan-tls") != 2 {
		t.Fatalf("the adapter holds %d users after convergence, want both desired users", e.adapter.count("trojan-tls"))
	}
}

// TestWorkerRejectsAStaleTokenAtTheTerminalCAS: a worker that lost its lease
// mid-flight must not be able to write the terminal state, even if it
// resumes with everything else in place.
func TestWorkerRejectsAStaleTokenAtTheTerminalCAS(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.worker.afterVerify = func() error {
		if _, err := e.db.Exec(`UPDATE node_mutation_leases
			SET acquired_at_ms = acquired_at_ms - 600000,
			    lease_expires_at_ms = lease_expires_at_ms - 600000
			WHERE node_id = 'node-1'`); err != nil {
			return err
		}
		coord := coordination.NewCoordinator(e.db)
		_, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerUserOperation, "takeover", time.Minute)
		return err
	}

	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("RunOnce error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	// The operation went back into the queue for the new owner; the stale
	// worker must not have written IN_SYNC.
	assertOperationState(t, e.db, OperationStateRetryable)
	assertCredentialSync(t, e.db, "VERIFYING", "UNKNOWN", nil)

	// The takeover lease expires; the retry acquires a fresh one.
	if _, err := e.db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id = 'node-1'`); err != nil {
		t.Fatalf("expire takeover lease: %v", err)
	}
	forceRetryNow(t, e.db)
	e.worker.afterVerify = nil
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED under the new lease", processed)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerResumesAfterACrashBetweenCheckpointAndMutation: the recovery
// revision exists but the runtime mutation never happened; the retry must
// not duplicate the checkpoint and must still apply the mutation.
func TestWorkerResumesAfterACrashBetweenCheckpointAndMutation(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.worker.afterCheckpoint = func() error { return errSimulatedCrash }

	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("RunOnce error = %v, want the simulated crash", err)
	}
	assertOperationState(t, e.db, OperationStateApplyingRuntime)
	for _, call := range e.calls.snapshot() {
		if call == "add_user" {
			t.Fatalf("calls = %v: the mutation ran before the simulated crash point", e.calls.snapshot())
		}
	}
	revisionsBefore := countRevisions(t, e.db)

	e.worker.afterCheckpoint = nil
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if revisionsAfter := countRevisions(t, e.db); revisionsAfter != revisionsBefore+0 && revisionsAfter != revisionsBefore {
		t.Fatalf("revision count went from %d to %d", revisionsBefore, revisionsAfter)
	}
	// The checkpoint for the generation exists exactly once (idempotent).
	var revisions int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE node_id='node-1' AND generation=1 AND kind='RECOVERY'`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 1 {
		t.Fatalf("%d recovery revisions for generation 1, want exactly 1", revisions)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerResumesAfterACrashBetweenMutationAndObservation: the runtime was
// mutated but the observation never happened; the retry re-reads the
// runtime and converges without repeating the mutation blindly.
func TestWorkerResumesAfterACrashBetweenMutationAndObservation(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.worker.afterMutate = func() error { return errSimulatedCrash }

	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("RunOnce error = %v, want the simulated crash", err)
	}
	assertOperationState(t, e.db, OperationStateVerifying)

	e.worker.afterMutate = nil
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if e.adapter.count("trojan-tls") != 1 {
		t.Fatalf("the adapter holds %d users, want exactly 1", e.adapter.count("trojan-tls"))
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// TestWorkerResumesAfterACrashBetweenObservationAndCommit: everything was
// applied and observed, but the terminal CAS never ran. The retry verifies
// again and commits exactly once.
func TestWorkerResumesAfterACrashBetweenObservationAndCommit(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.worker.afterVerify = func() error { return errSimulatedCrash }

	if _, err := e.worker.RunOnce(context.Background()); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("RunOnce error = %v, want the simulated crash", err)
	}
	assertOperationState(t, e.db, OperationStateVerifying)

	e.worker.afterVerify = nil
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

var errSimulatedCrash = errors.New("simulated crash")

func countRevisions(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	return count
}

func mustWorker(t *testing.T, db *sql.DB, repo *Repository, coord *coordination.Coordinator, checkpointer *config.Checkpointer, adapter *fakeAdapter) *OperationWorker {
	t.Helper()
	worker, err := NewOperationWorker(WorkerConfig{
		DB: db, Repo: repo, Coordinator: coord, Gate: permissiveGate{},
		Checkpointer: checkpointer, Adapter: adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewOperationWorker: %v", err)
	}
	return worker
}

func assertOperationState(t *testing.T, db *sql.DB, want OperationState) {
	t.Helper()
	var state string
	if err := db.QueryRow(`SELECT state FROM runtime_user_operations ORDER BY created_at_ms LIMIT 1`).Scan(&state); err != nil {
		t.Fatalf("read operation: %v", err)
	}
	if OperationState(state) != want {
		t.Fatalf("operation state = %s, want %s", state, want)
	}
}

func assertCredentialSync(t *testing.T, db *sql.DB, wantSync SyncState, wantVerified VerifiedState, wantObserved *bool) {
	t.Helper()
	var syncState, verified string
	var observed sql.NullInt64
	if err := db.QueryRow(`SELECT sync_state, credential_verified, observed_present FROM user_credentials`).Scan(
		&syncState, &verified, &observed); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if wantSync != "" && SyncState(syncState) != wantSync {
		t.Fatalf("sync_state = %s, want %s", syncState, wantSync)
	}
	if wantVerified != "" && VerifiedState(verified) != wantVerified {
		t.Fatalf("credential_verified = %s, want %s", verified, wantVerified)
	}
	switch {
	case wantObserved == nil && observed.Valid:
		t.Fatalf("observed_present = %d, want NULL", observed.Int64)
	case wantObserved != nil && !observed.Valid:
		t.Fatalf("observed_present = NULL, want %v", *wantObserved)
	case wantObserved != nil && observed.Valid:
		want := int64(0)
		if *wantObserved {
			want = 1
		}
		if observed.Int64 != want {
			t.Fatalf("observed_present = %d, want %d", observed.Int64, want)
		}
	}
}

// forceRetryNow clears the retry backoff so a test can retry immediately.
func forceRetryNow(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`UPDATE runtime_user_operations SET next_attempt_at_ms = 0`); err != nil {
		t.Fatalf("clear retry backoff: %v", err)
	}
}

func presentPtr(value bool) *bool { return &value }

// TestRotateDispatchesTheRuntimeReplacementAndNeverClaimsVerified pins the
// rotation chain: the runtime already holds the old credential before the
// rotation, so the only way the runtime can end up with the new secret is
// the dispatched Remove+Add. The content axis stays UNVERIFIABLE: presence
// is observed, credential equality is not.
func TestRotateDispatchesTheRuntimeReplacementAndNeverClaimsVerified(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("old-secret"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	if _, err := e.service.Rotate(context.Background(), credentialUserID(t, e.db, op.CredentialID), "new-secret"); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (REPLACE): %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}

	// Dispatch evidence: the runtime key existed with the old secret before
	// the rotation; after it, the runtime must hold the new one.
	users, err := e.adapter.ListRuntimeUsers(context.Background(), "trojan-tls")
	if err != nil {
		t.Fatalf("ListRuntimeUsers: %v", err)
	}
	if len(users) != 1 || users[0].Credential.Secret != "new-secret" {
		t.Fatalf("runtime users = %+v, want exactly the rotated credential", users)
	}

	// Claim evidence: the operation succeeded on presence + UNVERIFIABLE
	// content, and the VERIFIED state is never written by this flow.
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
	var verifiedRows int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM user_credentials WHERE credential_verified = 'VERIFIED'`).Scan(&verifiedRows); err != nil {
		t.Fatalf("count verified rows: %v", err)
	}
	if verifiedRows != 0 {
		t.Fatalf("%d rows claim VERIFIED without comparison evidence", verifiedRows)
	}
}

// TestCheckpointSuccessWithFailedMutationStaysRecoverable pins the rule for
// the checkpoint-succeeded-but-mutation-failed window: the recovery
// revision exists, the operation is RETRYABLE, the credential is DRIFTED
// and never IN_SYNC; the retry converges with exactly one revision.
func TestCheckpointSuccessWithFailedMutationStaysRecoverable(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	e.adapter.errAdd = core.NewError(core.ErrDeadlineExceeded, "AddUser", "timeout")

	if _, err := e.worker.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded despite the mutation timeout")
	}
	// The checkpoint ran and published before the mutation failed.
	calls := e.calls.snapshot()
	if len(calls) < 3 || calls[0] != "render" || calls[1] != "validate" {
		t.Fatalf("calls = %v, want render+validate before the failed mutation", calls)
	}
	for _, call := range calls {
		if call == "list_users" {
			t.Fatalf("calls = %v: no observation happened before the failed mutation", calls)
		}
	}
	var revisions int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE kind='RECOVERY'`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 1 {
		t.Fatalf("%d recovery revisions after the failed mutation, want 1 (the checkpoint succeeded)", revisions)
	}
	assertOperationState(t, e.db, OperationStateRetryable)
	assertCredentialSync(t, e.db, "DRIFTED", "", nil)

	// The retry converges on the same revision.
	e.adapter.errAdd = nil
	forceRetryNow(t, e.db)
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE kind='RECOVERY'`).Scan(&revisions); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if revisions != 1 {
		t.Fatalf("%d recovery revisions after the retry, want still 1", revisions)
	}
}

// recordingSeeder records the seeding calls of the worker.
type recordingSeeder struct {
	calls *callLog
	err   error
	keys  []string
}

func (s *recordingSeeder) SeedKnownZeroUser(_ context.Context, _ string, runtimeKey string) error {
	s.calls.add("seed_zero")
	s.keys = append(s.keys, runtimeKey)
	return s.err
}

// TestWorkerSeedsTheZeroCursorBeforeTheRuntimeAdd pins the Task 8 seam: the
// seeder runs after the checkpoint and before AddRuntimeUser, so the first
// counter of the new user is fully countable.
func TestWorkerSeedsTheZeroCursorBeforeTheRuntimeAdd(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	seeder := &recordingSeeder{calls: e.calls}
	e.worker.zeroSeeder = seeder

	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	calls := e.calls.snapshot()
	want := []string{"render", "validate", "seed_zero", "add_user", "list_users"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v (the seed must precede the runtime add)", calls, want)
		}
	}
	if len(seeder.keys) != 1 {
		t.Fatalf("seeded keys = %v, want exactly the new runtime key", seeder.keys)
	}
}

// TestWorkerKeepsTheOperationRetryableWhenTheSeedFails: without the zero
// cursor the user must never reach the runtime, and the operation stays
// recoverable.
func TestWorkerKeepsTheOperationRetryableWhenTheSeedFails(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	seeder := &recordingSeeder{calls: e.calls, err: core.NewError(core.ErrUnavailable, "SeedKnownZeroUser", "database busy")}
	e.worker.zeroSeeder = seeder

	if _, err := e.worker.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded despite the seed failure")
	}
	for _, call := range e.calls.snapshot() {
		if call == "add_user" {
			t.Fatalf("calls = %v: the user reached the runtime without a zero cursor", e.calls.snapshot())
		}
	}
	assertOperationState(t, e.db, OperationStateRetryable)
	assertCredentialSync(t, e.db, "DRIFTED", "", nil)

	// The seeder recovers; the retry converges.
	seeder.err = nil
	forceRetryNow(t, e.db)
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("retry RunOnce: %v", err)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(true))
}

// restartingAdapter makes the runtime API unavailable for a short window
// after a controlled restart. It emulates the real sequence: the restarted
// process is launched, while the existing gRPC channel still has to
// reconnect before it can answer.
type restartingAdapter struct {
	*fakeAdapter
	downtime time.Duration

	mu               sync.Mutex
	unavailableUntil time.Time
}

func (a *restartingAdapter) simulateRestart() {
	a.fakeAdapter.clear()
	a.mu.Lock()
	a.unavailableUntil = time.Now().Add(a.downtime)
	a.mu.Unlock()
}

func (a *restartingAdapter) ListRuntimeUsers(ctx context.Context, inboundTag string) ([]core.RuntimeUser, error) {
	a.mu.Lock()
	ready := !time.Now().Before(a.unavailableUntil)
	a.mu.Unlock()
	if !ready {
		return nil, core.NewError(core.ErrUnavailable, "ListRuntimeUsers", "core is starting")
	}
	return a.fakeAdapter.ListRuntimeUsers(ctx, inboundTag)
}

// restartingController performs the controlled restart and opens the
// adapter's simulated startup window.
type restartingController struct {
	adapter *restartingAdapter

	mu       sync.Mutex
	restarts int
}

func (c *restartingController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true, PID: 4242}, nil
}

func (c *restartingController) Restart(context.Context) error {
	c.mu.Lock()
	c.restarts++
	c.mu.Unlock()
	c.adapter.simulateRestart()
	return nil
}

func (c *restartingController) restartCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restarts
}

// TestDropAllWaitsForTheRestartedCoreAPI pins the isolated Stage 2 failure:
// Restart returns when the process is launched, but the existing gRPC channel
// still needs a bounded reconnect window. An immediate observation fails, and
// a retry restarts the core again before it can be observed, so the user never
// reaches REVOKED. The worker must wait for the API before the authoritative
// read and must restart the core exactly once.
func TestDropAllWaitsForTheRestartedCoreAPI(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}

	adapter := &restartingAdapter{fakeAdapter: e.adapter, downtime: 300 * time.Millisecond}
	controller := &restartingController{adapter: adapter}
	e.worker.adapter = adapter
	e.worker.controller = controller

	if _, err := e.service.Revoke(context.Background(), credentialUserID(t, e.db, op.CredentialID), RevokeDropAll); err != nil {
		t.Fatalf("Revoke(DROP_ALL): %v", err)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (DROP_ALL): %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if controller.restartCount() != 1 {
		t.Fatalf("restarts = %d, want exactly 1", controller.restartCount())
	}
	var status string
	if err := e.db.QueryRow(`SELECT status FROM users`).Scan(&status); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "REVOKED" {
		t.Fatalf("user status = %s, want REVOKED after the observed removal", status)
	}
}
