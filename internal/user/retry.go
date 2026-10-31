package user

import (
	"context"
	"database/sql"
	"errors"

	"netdock/internal/audit"
	"netdock/internal/core"
	"netdock/internal/database"
)

// RetryOperation returns a RETRYABLE or FAILED operation to the queue so the
// operation worker re-executes it. The operation must still target the
// current desired generation: a stale operation carries no intent authority
// and is rejected instead of silently superseding it.
//
// The retry does not change the desired generation. It resets the attempt
// budget, clears the recorded error and moves the credential back to
// PENDING, so the next worker pass performs the normal checkpoint-before-
// runtime sequence.
func (s *Service) RetryOperation(ctx context.Context, operationID string) (*Operation, error) {
	const op = "user.Service.RetryOperation"
	if operationID == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "operation id is required")
	}
	existing, err := s.repo.FindOperation(ctx, operationID)
	if err != nil {
		return nil, err
	}
	lease, err := s.acquire(ctx, existing.NodeID, op)
	if err != nil {
		return nil, err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, existing.NodeID); err != nil {
		return nil, err
	}

	var retried *Operation
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := s.repo.generationTx(ctx, tx, existing.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		operation, err := s.repo.findOperationTx(ctx, tx, operationID)
		if err != nil {
			return err
		}
		if operation.State != OperationStateRetryable && operation.State != OperationStateFailed {
			return ErrOperationNotRetryable
		}
		if operation.TargetGeneration < generation {
			return ErrOperationStale
		}
		if operation.TargetGeneration > generation {
			return core.NewError(core.ErrInternal, op, "the operation targets a future generation")
		}
		if err := s.repo.requeueOperationTx(ctx, tx, operationID); err != nil {
			return err
		}
		if err := s.repo.markCredentialSyncTx(ctx, tx, operation.CredentialID,
			SyncPending, VerifiedUnknown, nil, operation.TargetGeneration, "", ""); err != nil {
			return err
		}
		operation.State = OperationStatePending
		operation.Attempts = 0
		operation.ErrorCode = ""
		operation.ErrorMessage = ""
		operation.NextAttemptAtMs = nil
		retried = operation
		return nil
	})
	if err != nil {
		s.logger.Warn("operation retry failed",
			"operation_id", operationID, "error_class", errorClassName(err))
		return nil, err
	}
	s.auditOperationRetry(ctx, retried)
	s.logger.Info("operation requeued",
		"node_id", retried.NodeID, "operation_id", retried.ID,
		"target_generation", retried.TargetGeneration)
	return retried, nil
}

// auditOperationRetry records the requeue without credential material.
func (s *Service) auditOperationRetry(ctx context.Context, operation *Operation) {
	if s.audits == nil || operation == nil {
		return
	}
	event := audit.NewEvent("user.operation.retry", "operation", audit.OutcomeSuccess)
	event.ActorType = audit.ActorSystem
	event.ResourceID = operation.ID
	event.Details = map[string]any{
		"node_id": operation.NodeID, "operation_id": operation.ID,
		"generation": operation.TargetGeneration,
	}
	if err := s.audits.Append(ctx, event); err != nil {
		s.logger.Warn("audit append failed", "action", "user.operation.retry")
	}
}

// ensure errors is used by the retry sentinel comparisons in callers.
var _ = errors.Is
