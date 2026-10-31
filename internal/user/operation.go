package user

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// OperationWorker drains the runtime user operation queue of all nodes.
//
// The worker is the only caller of the checkpoint-before-mutation sequence
// of ARCHITECTURE_DESIGN.md section 6.3:
//
//	lease -> supersede stale -> checkpoint -> runtime mutation -> fresh
//	observation -> fenced terminal CAS
//
// Every external side effect happens under the node mutation lease, and
// every state transition is a fenced compare-and-swap against the lease
// token and the operation's target generation.
type OperationWorker struct {
	db           *sql.DB
	repo         *Repository
	coord        *coordination.Coordinator
	gate         MutationGate
	checkpointer *config.Checkpointer
	adapter      core.RuntimeUserManager
	controller   core.ProcessController
	zeroSeeder   ZeroCursorSeeder
	logger       *slog.Logger
	maxAttempts  int

	// Test seams; nil in production. They run at the documented crash
	// boundaries and abort the run when they return an error.
	afterCheckpoint func() error
	afterMutate     func() error
	afterVerify     func() error
}

// ZeroCursorSeeder seeds the known-zero traffic cursor of a brand-new user
// before its runtime AddUser, so the first observed counter is fully
// countable. The traffic package implements it (Task 8); it is an optional
// seam so the user package never depends on the traffic package.
type ZeroCursorSeeder interface {
	// SeedKnownZeroUser must be idempotent.
	SeedKnownZeroUser(ctx context.Context, nodeID, runtimeKey string) error
}

// WorkerConfig configures an OperationWorker.
type WorkerConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Repo is the repository.
	Repo *Repository
	// Coordinator is the node mutation coordinator.
	Coordinator *coordination.Coordinator
	// Gate refuses runtime side effects while the latest deployment is
	// DEGRADED. It is required.
	Gate MutationGate
	// Checkpointer publishes the recovery checkpoint.
	Checkpointer *config.Checkpointer
	// Adapter applies and observes the runtime mutations.
	Adapter core.RuntimeUserManager
	// Controller performs the controlled whole-core restart required by
	// RESTART_CORE_DROP_ALL. It may be nil for deployments that only use
	// REJECT_NEW; a drop-all operation then stays retryable.
	Controller core.ProcessController
	// ZeroSeeder seeds the known-zero traffic cursor before a runtime ADD.
	// When nil, the seeding is skipped (no traffic accounting wired).
	ZeroSeeder ZeroCursorSeeder
	// Logger receives operation events without credential material.
	Logger *slog.Logger
	// MaxAttempts bounds the retries before an operation ends FAILED. Zero
	// means the default.
	MaxAttempts int
}

// DefaultOperationMaxAttempts bounds how often a recoverable failure may be
// retried before the operation is declared failed.
const DefaultOperationMaxAttempts = 10

// operationLeaseTTL bounds one worker run. A crashed worker loses the lease
// and a takeover can proceed.
const operationLeaseTTL = 60 * time.Second

// restartedCoreReadyTimeout bounds how long the worker waits for the API of a
// restarted core. ProcessController.Restart reports the process launch, not
// gRPC readiness: the channel created for the previous process still has to
// reconnect. Without this bounded window an immediate observation fails, and
// every retry restarts the core again before it can be observed.
const restartedCoreReadyTimeout = 10 * time.Second

// restartedCoreReadyInterval is the pause between readiness reads.
const restartedCoreReadyInterval = 200 * time.Millisecond

// NewOperationWorker returns a worker.
func NewOperationWorker(cfg WorkerConfig) (*OperationWorker, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "database is required")
	}
	if cfg.Repo == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "repository is required")
	}
	if cfg.Coordinator == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "coordinator is required")
	}
	if cfg.Gate == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "deployment mutation gate is required")
	}
	if cfg.Checkpointer == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "checkpointer is required")
	}
	if cfg.Adapter == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewOperationWorker", "adapter is required")
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultOperationMaxAttempts
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &OperationWorker{
		db: cfg.DB, repo: cfg.Repo, coord: cfg.Coordinator, gate: cfg.Gate,
		checkpointer: cfg.Checkpointer,
		adapter:      cfg.Adapter, controller: cfg.Controller, zeroSeeder: cfg.ZeroSeeder,
		logger: logger, maxAttempts: maxAttempts,
	}, nil
}

// RunOnce processes at most one operation. It returns the processed
// operation, or nil when the queue is drained. Operations that turned out
// stale are superseded silently and the next one is picked.
func (w *OperationWorker) RunOnce(ctx context.Context) (*Operation, error) {
	for {
		op, err := w.repo.nextOperation(ctx)
		if err != nil {
			return nil, err
		}
		if op == nil {
			return nil, nil
		}
		processed, err := w.process(ctx, op)
		if err != nil {
			return nil, err
		}
		if processed.State == OperationStateSuperseded {
			continue
		}
		return processed, nil
	}
}

// process runs one operation to a terminal state or a recoverable stop.
func (w *OperationWorker) process(ctx context.Context, op *Operation) (*Operation, error) {
	lease, err := w.coord.Acquire(ctx, op.NodeID, coordination.OwnerUserOperation, "op-"+op.ID, operationLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer w.releaseLease(lease)

	// DEGRADED means the active configuration is unknown or the rollback
	// failed. Applying a queued runtime mutation then would make the unknown
	// state even harder to reason about, so the operation stays queued and
	// untouched until an operator resolves the node.
	if err := w.gate.AssertNodeMutable(ctx, op.NodeID); err != nil {
		return nil, err
	}

	// Stale operations of an older desired generation carry no side effect
	// authority anymore: their intent is part of the newer desired state.
	superseded, err := w.supersedeIfStale(ctx, lease, op)
	if err != nil {
		return nil, err
	}
	if superseded {
		return op, nil
	}

	// 1. Checkpoint. The recovery configuration must contain the desired
	// state before the runtime mutation runs.
	if err := w.claim(ctx, lease, op); err != nil {
		return nil, err
	}
	snapshot, err := w.repo.SnapshotDesired(ctx, op.NodeID)
	if err != nil {
		return nil, err
	}
	if snapshot.Generation != op.TargetGeneration {
		// The desired state moved while the snapshot was read; the
		// operation is stale by definition.
		superseded, err := w.supersedeIfStale(ctx, lease, op)
		if err != nil {
			return nil, err
		}
		if superseded {
			return op, nil
		}
		return nil, core.NewErrorf(core.ErrInternal, "user.OperationWorker.process",
			"operation generation %d is newer than the desired generation %d", op.TargetGeneration, snapshot.Generation)
	}
	if _, err := w.checkpointer.Checkpoint(ctx, lease, config.DesiredSnapshot{
		NodeID:     op.NodeID,
		Generation: snapshot.Generation,
		Config:     snapshot.Config,
	}); err != nil {
		return w.checkpointFailed(ctx, lease, op, err)
	}
	if err := w.transition(ctx, lease, op, OperationStateApplyingRuntime, SyncApplyingRuntime); err != nil {
		return nil, err
	}
	if w.afterCheckpoint != nil {
		if err := w.afterCheckpoint(); err != nil {
			return nil, err
		}
	}

	// 1b. Seed the known-zero traffic cursor before the runtime mutation:
	// the first counter of the new user must be fully countable. A failed
	// seed aborts the mutation.
	if w.zeroSeeder != nil && (op.Kind == OperationKindAdd || op.Kind == OperationKindReplace) {
		cred, err := w.repo.FindCredential(ctx, op.CredentialID)
		if err != nil {
			return nil, err
		}
		if err := w.zeroSeeder.SeedKnownZeroUser(ctx, op.NodeID, cred.RuntimeKey); err != nil {
			w.logger.Warn("operation zero-cursor seeding failed",
				slog.String("node_id", op.NodeID),
				slog.String("operation_id", op.ID),
				slog.String("error_class", errorClassName(err)))
			if markErr := w.markRetryable(ctx, lease, op, "SEED_FAILED", err.Error()); markErr != nil {
				return nil, markErr
			}
			return nil, err
		}
	}

	// 2. Runtime mutation. RESTART_CORE_DROP_ALL never calls RemoveUser: the
	// checkpoint already excludes the user, and a controlled whole-core
	// restart loads that configuration. A restart error is an unknown
	// outcome; the fresh observation below decides.
	if op.Kind == OperationKindRemove && op.RevokeMode == RevokeDropAll {
		if w.controller == nil {
			if markErr := w.markRetryable(ctx, lease, op, "RESTART_UNAVAILABLE",
				"no process controller is configured for RESTART_CORE_DROP_ALL"); markErr != nil {
				return nil, markErr
			}
			return nil, core.NewError(core.ErrUnavailable, "user.OperationWorker.process",
				"RESTART_CORE_DROP_ALL requires a process controller")
		}
		if err := w.controller.Restart(ctx); err != nil {
			w.logger.Warn("drop-all restart outcome is unknown; observing the runtime",
				slog.String("node_id", op.NodeID), slog.String("operation_id", op.ID),
				slog.String("error_class", errorClassName(err)))
		}
		// A successful Restart only proves the process was launched. Wait for
		// the restarted API before the authoritative read, otherwise the
		// observation races the new process and its reconnecting channel, and
		// every retry restarts the core again.
		if err := w.waitForRestartedCore(ctx, op); err != nil {
			return w.observationFailed(ctx, lease, op, err)
		}
	} else if mutateErr := w.mutate(ctx, op); mutateErr != nil && !isCandidateSuccess(mutateErr) {
		return w.mutationFailed(ctx, lease, op, mutateErr)
	}
	if err := w.transition(ctx, lease, op, OperationStateVerifying, SyncVerifying); err != nil {
		return nil, err
	}
	if w.afterMutate != nil {
		if err := w.afterMutate(); err != nil {
			return nil, err
		}
	}

	// 3. Fresh authoritative observation.
	matched, err := w.verify(ctx, op)
	if err != nil {
		return w.observationFailed(ctx, lease, op, err)
	}
	if !matched {
		return w.observationMismatch(ctx, lease, op)
	}
	if w.afterVerify != nil {
		if err := w.afterVerify(); err != nil {
			return nil, err
		}
	}

	// 4. Fenced terminal CAS.
	if err := w.complete(ctx, lease, op); err != nil {
		// The fence rejected the terminal transition: the lease was taken
		// over or the generation moved. The operation goes back into the
		// queue for the new owner; the replay is idempotent.
		w.logger.Warn("operation terminal CAS failed",
			slog.String("node_id", op.NodeID),
			slog.String("operation_id", op.ID),
			slog.String("error_class", errorClassName(err)))
		if requeueErr := w.requeue(ctx, op, "TERMINAL_CAS_FAILED"); requeueErr != nil {
			return nil, requeueErr
		}
		return nil, err
	}
	return op, nil
}

// requeue returns a claimed operation to the queue without a fence: the
// stale worker cannot verify against the lease it lost. The operation is
// idempotent, so the new owner re-runs it safely.
func (w *OperationWorker) requeue(ctx context.Context, op *Operation, code string) error {
	_, err := w.db.ExecContext(ctx, `
		UPDATE runtime_user_operations
		SET state = 'RETRYABLE', next_attempt_at_ms = `+dbNow+`,
		    error_code = ?, updated_at_ms = `+dbNow+`
		WHERE id = ?`, code, op.ID)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.OperationWorker.requeue", "requeue operation: %v", err)
	}
	op.State = OperationStateRetryable
	return nil
}

// supersedeIfStale marks the operation (and every other open operation of
// an older generation) SUPERSEDED under the fence.
func (w *OperationWorker) supersedeIfStale(ctx context.Context, lease *coordination.Lease, op *Operation) (bool, error) {
	var superseded bool
	err := database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		current, err := w.repo.generationTx(ctx, tx, op.NodeID)
		if err != nil {
			return err
		}
		if op.TargetGeneration >= current {
			return nil
		}
		if _, err := w.repo.supersedeStaleTx(ctx, tx, lease, op.NodeID, current); err != nil {
			return err
		}
		superseded = true
		op.State = OperationStateSuperseded
		return nil
	})
	if err != nil {
		return false, err
	}
	if superseded {
		w.logger.Info("operation superseded by a newer desired generation",
			slog.String("node_id", op.NodeID),
			slog.String("operation_id", op.ID),
			slog.Int64("target_generation", op.TargetGeneration))
	}
	return superseded, nil
}

// claim counts the attempt and moves the operation into CHECKPOINTING.
func (w *OperationWorker) claim(ctx context.Context, lease *coordination.Lease, op *Operation) error {
	return database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if err := w.repo.attemptOperationTx(ctx, tx, op); err != nil {
			return err
		}
		return w.repo.transitionOperationTx(ctx, tx, lease, op, OperationStateCheckingpoint)
	})
}

// transition moves the operation and mirrors the state onto the credential.
func (w *OperationWorker) transition(ctx context.Context, lease *coordination.Lease, op *Operation, state OperationState, sync SyncState) error {
	return database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if err := w.repo.transitionOperationTx(ctx, tx, lease, op, state); err != nil {
			return err
		}
		// The credential mirrors the phase; the comparison axis stays
		// untouched until a fresh observation exists.
		return w.repo.markCredentialSyncTx(ctx, tx, op.CredentialID, sync, VerifiedUnknown, nil, op.TargetGeneration, "", "")
	})
}

// checkpointFailed classifies the checkpoint error: a rejected candidate
// means the desired state itself is invalid (terminal FAILED); everything
// else is recoverable.
func (w *OperationWorker) checkpointFailed(ctx context.Context, lease *coordination.Lease, op *Operation, err error) (*Operation, error) {
	w.logger.Warn("operation checkpoint failed",
		slog.String("node_id", op.NodeID),
		slog.String("operation_id", op.ID),
		slog.String("error_class", errorClassName(err)))
	if errors.Is(err, config.ErrValidationFailed) {
		return w.fail(ctx, lease, op, "VALIDATION_FAILED", err.Error(), err)
	}
	if markErr := w.markRetryable(ctx, lease, op, "CHECKPOINT_FAILED", err.Error()); markErr != nil {
		return nil, markErr
	}
	return nil, err
}

// isCandidateSuccess reports whether a mutation error is actually a
// candidate success: the runtime already matches, and the fresh observation
// decides.
func isCandidateSuccess(err error) bool {
	return errors.Is(err, core.ErrAlreadyExists) || errors.Is(err, core.ErrNotFound)
}

// mutationFailed classifies the runtime mutation error. An invalid argument
// is a bug against a validated configuration and ends the operation.
// Everything else is an unknown outcome and stays recoverable.
func (w *OperationWorker) mutationFailed(ctx context.Context, lease *coordination.Lease, op *Operation, err error) (*Operation, error) {
	w.logger.Warn("operation runtime mutation failed",
		slog.String("node_id", op.NodeID),
		slog.String("operation_id", op.ID),
		slog.String("error_class", errorClassName(err)))
	switch {
	case errors.Is(err, core.ErrInvalidArgument):
		return w.fail(ctx, lease, op, "INVALID_ARGUMENT", err.Error(), err)
	default:
		if markErr := w.markRetryable(ctx, lease, op, "RUNTIME_UNAVAILABLE", err.Error()); markErr != nil {
			return nil, markErr
		}
		return nil, err
	}
}

// observationFailed: the runtime could not be observed authoritatively, so
// nothing may be claimed.
func (w *OperationWorker) observationFailed(ctx context.Context, lease *coordination.Lease, op *Operation, err error) (*Operation, error) {
	w.logger.Warn("operation observation failed",
		slog.String("node_id", op.NodeID),
		slog.String("operation_id", op.ID),
		slog.String("error_class", errorClassName(err)))
	if markErr := w.markRetryable(ctx, lease, op, "OBSERVATION_FAILED", err.Error()); markErr != nil {
		return nil, markErr
	}
	return nil, err
}

// observationMismatch: the runtime disagrees with the desired presence.
func (w *OperationWorker) observationMismatch(ctx context.Context, lease *coordination.Lease, op *Operation) (*Operation, error) {
	const message = "the observed runtime state does not match the desired presence"
	if op.Attempts >= w.maxAttempts {
		return w.fail(ctx, lease, op, "OBSERVED_MISMATCH", message, core.NewErrorf(core.ErrUnavailable, "user.OperationWorker.observationMismatch", "%s", message))
	}
	if markErr := w.markRetryable(ctx, lease, op, "OBSERVED_MISMATCH", message); markErr != nil {
		return nil, markErr
	}
	return nil, core.NewErrorf(core.ErrUnavailable, "user.OperationWorker.observationMismatch", "%s", message)
}

// markRetryable leaves the operation recoverable and the credential DRIFTED.
func (w *OperationWorker) markRetryable(ctx context.Context, lease *coordination.Lease, op *Operation, code, message string) error {
	return database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if err := w.repo.markOperationRetryableTx(ctx, tx, lease, op, code, message); err != nil {
			return err
		}
		return w.repo.markCredentialSyncTx(ctx, tx, op.CredentialID, SyncDrifted, VerifiedUnknown, nil, op.TargetGeneration, code, message)
	})
}

// fail ends the operation, mirrors ERROR onto the credential and returns
// the classified failure to the caller.
func (w *OperationWorker) fail(ctx context.Context, lease *coordination.Lease, op *Operation, code, message string, cause error) (*Operation, error) {
	err := database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if err := w.repo.markOperationFailedTx(ctx, tx, lease, op, code, message); err != nil {
			return err
		}
		return w.repo.markCredentialSyncTx(ctx, tx, op.CredentialID, SyncError, VerifiedUnknown, nil, op.TargetGeneration, code, message)
	})
	if err != nil {
		return nil, err
	}
	w.logger.Warn("operation failed",
		slog.String("node_id", op.NodeID),
		slog.String("operation_id", op.ID),
		slog.String("error_code", code))
	return op, cause
}

// mutate applies the runtime mutation for the operation kind. The REPLACE
// removes the old credential and adds the new one; both must succeed or be
// classified before the verification decides.
func (w *OperationWorker) mutate(ctx context.Context, op *Operation) error {
	cred, err := w.repo.FindCredential(ctx, op.CredentialID)
	if err != nil {
		return err
	}
	inbound, err := w.repo.FindInbound(ctx, cred.InboundID)
	if err != nil {
		return err
	}
	user := core.RuntimeUser{
		RuntimeKey: cred.RuntimeKey,
		Protocol:   cred.Protocol,
		Level:      0,
		Credential: core.CredentialMaterial{
			Protocol: cred.Protocol,
			Secret:   string(cred.Secret),
		},
	}
	switch op.Kind {
	case OperationKindAdd:
		return w.adapter.AddRuntimeUser(ctx, inbound.Tag, user)
	case OperationKindRemove:
		return w.adapter.RemoveRuntimeUser(ctx, inbound.Tag, cred.RuntimeKey)
	case OperationKindReplace:
		if err := w.adapter.RemoveRuntimeUser(ctx, inbound.Tag, cred.RuntimeKey); err != nil {
			return err
		}
		return w.adapter.AddRuntimeUser(ctx, inbound.Tag, user)
	default:
		return core.NewErrorf(core.ErrInternal, "user.OperationWorker.mutate", "unknown operation kind %q", op.Kind)
	}
}

// verify reads the runtime back and checks the presence of the runtime key.
func (w *OperationWorker) verify(ctx context.Context, op *Operation) (bool, error) {
	cred, err := w.repo.FindCredential(ctx, op.CredentialID)
	if err != nil {
		return false, err
	}
	inbound, err := w.repo.FindInbound(ctx, cred.InboundID)
	if err != nil {
		return false, err
	}
	observed, err := w.adapter.ListRuntimeUsers(ctx, inbound.Tag)
	if err != nil {
		return false, err
	}
	present := false
	for _, user := range observed {
		if user.RuntimeKey == cred.RuntimeKey {
			present = true
			break
		}
	}
	switch op.Kind {
	case OperationKindAdd, OperationKindReplace:
		return present, nil
	case OperationKindRemove:
		return !present, nil
	default:
		return false, core.NewErrorf(core.ErrInternal, "user.OperationWorker.verify", "unknown operation kind %q", op.Kind)
	}
}

// waitForRestartedCore waits, with a bound, until the restarted core answers
// an authoritative runtime read. A failed or unreachable read is never
// interpreted as success: the call only returns nil when ListRuntimeUsers
// completed, and the verification right after it still decides the presence.
func (w *OperationWorker) waitForRestartedCore(ctx context.Context, op *Operation) error {
	cred, err := w.repo.FindCredential(ctx, op.CredentialID)
	if err != nil {
		return err
	}
	inbound, err := w.repo.FindInbound(ctx, cred.InboundID)
	if err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, restartedCoreReadyTimeout)
	defer cancel()
	var lastErr error
	for {
		if _, err := w.adapter.ListRuntimeUsers(waitCtx, inbound.Tag); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return core.NewErrorf(core.ErrUnavailable, "user.OperationWorker.waitForRestartedCore",
				"the restarted core did not answer within %s: %v", restartedCoreReadyTimeout, lastErr)
		case <-time.After(restartedCoreReadyInterval):
		}
	}
}

// complete runs the terminal CAS: the operation becomes SUCCEEDED and the
// credential becomes IN_SYNC with the observed presence. The credential
// content stays UNVERIFIABLE: the runtime API redacts credentials, and
// claiming more would pretend an unobservable consistency.
func (w *OperationWorker) complete(ctx context.Context, lease *coordination.Lease, op *Operation) error {
	var present bool
	switch op.Kind {
	case OperationKindAdd, OperationKindReplace:
		present = true
	case OperationKindRemove:
		present = false
	}
	return database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, op.TargetGeneration); err != nil {
			return err
		}
		if err := w.repo.transitionOperationTx(ctx, tx, lease, op, OperationStateSucceeded); err != nil {
			return err
		}
		if err := w.repo.markCredentialSyncTx(ctx, tx, op.CredentialID, SyncInSync, VerifiedUnverifiable, &present, op.TargetGeneration, "", ""); err != nil {
			return err
		}
		// A revoke completes when the observed removal happened, for both
		// REJECT_NEW and the controlled RESTART_CORE_DROP_ALL.
		if op.RevokeMode != "" {
			var userID string
			if err := tx.QueryRowContext(ctx,
				`SELECT user_id FROM user_credentials WHERE id = ?`, op.CredentialID).Scan(&userID); err != nil {
				return core.NewErrorf(core.ErrUnavailable, "user.OperationWorker.complete", "read credential user: %v", err)
			}
			if err := w.repo.updateUserStatusTx(ctx, tx, userID, userStatusRevoked); err != nil {
				return err
			}
		}
		return nil
	})
}

// releaseLease releases the worker lease.
func (w *OperationWorker) releaseLease(lease *coordination.Lease) {
	if err := lease.Release(context.Background()); err != nil {
		w.logger.Debug("operation lease release failed", slog.String("class", errorClassName(err)))
	}
}
