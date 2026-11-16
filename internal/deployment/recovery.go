package deployment

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
)

// Recover resumes or terminates a nonterminal deployment after a crash.
//
// The active file hash is the only ground truth about what the core will
// load: it is compared with the candidate and the previous revision. A
// file that matches neither ends in DEGRADED without being overwritten. A
// candidate that is already active gets one controlled restart (the restart
// outcome is unknown after a crash, so it is re-dispatched) followed by the
// layered health checks; the deployment only becomes ACTIVE when they pass.
func (s *Service) Recover(ctx context.Context, nodeID string) (*Deployment, error) {
	const op = "deployment.Service.Recover"
	if strings.TrimSpace(nodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	ownerID, err := coordination.NewProcessOwnerID("deployment-recover-" + ulid.Make().String())
	if err != nil {
		return nil, err
	}
	lease, err := s.coord.AcquireAfterProcessExit(ctx, nodeID, coordination.OwnerDeployment,
		ownerID, deploymentLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer s.releaseLease(lease)

	dep, err := s.repo.NonTerminal(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if dep == nil {
		return nil, nil
	}
	generation, err := s.users.Generation(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	activeHash, activeExists, err := s.store.RuntimeHash(nodeID)
	if err != nil {
		return nil, err
	}

	candidate, err := s.store.FindRevision(ctx, dep.CandidateRevisionID)
	if err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "CANDIDATE_REVISION_MISSING", err)
	}
	var previous *config.Revision
	if dep.PreviousRevisionID != "" {
		previous, err = s.store.FindRevision(ctx, dep.PreviousRevisionID)
		if err != nil {
			return s.recoverDegrade(ctx, lease, dep, generation, "PREVIOUS_REVISION_MISSING", err)
		}
	}
	matchesCandidate := activeExists && activeHash == candidate.ContentSHA256
	matchesPrevious := previous != nil && activeExists && activeHash == previous.ContentSHA256

	switch dep.State {
	case StateValidating, StateReady:
		// The active file never became the candidate: no side effect is
		// outstanding, so the deployment is rejected.
		if !matchesCandidate {
			s.transitionOrLog(ctx, lease, dep, StateRejected, generation, "CRASH_BEFORE_APPLY", "the deployment crashed before publishing the candidate")
			s.audit(ctx, audit.OutcomeFailure, actionPublish, "", dep, "CRASH_BEFORE_APPLY")
			return dep, nil
		}
		return s.finishRecoveredCandidate(ctx, lease, dep, generation, candidate)

	case StateApplying, StateVerifying:
		if matchesCandidate {
			return s.finishRecoveredCandidate(ctx, lease, dep, generation, candidate)
		}
		if matchesPrevious {
			return s.completeRecoveredRollback(ctx, lease, dep, generation, previous)
		}
		if s.activeRevisionIsNewer(ctx, dep, candidate, previous) {
			return s.rejectSuperseded(ctx, lease, dep, generation)
		}
		return s.recoverDegrade(ctx, lease, dep, generation, "UNKNOWN_ACTIVE_CONTENT",
			ErrUnknownActiveContent)

	case StateRollingBack:
		if matchesPrevious {
			return s.completeRecoveredRollback(ctx, lease, dep, generation, previous)
		}
		if matchesCandidate && previous != nil {
			return s.recoverRollback(ctx, lease, dep, generation, previous)
		}
		if s.activeRevisionIsNewer(ctx, dep, candidate, previous) {
			return s.rejectSuperseded(ctx, lease, dep, generation)
		}
		return s.recoverDegrade(ctx, lease, dep, generation, "UNKNOWN_ACTIVE_CONTENT",
			ErrUnknownActiveContent)
	}
	return nil, core.NewErrorf(core.ErrInternal, op, "deployment %q is in an unexpected state %q", dep.ID, dep.State)
}

// finishRecoveredCandidate verifies an already published candidate and
// completes the deployment. The restart is re-dispatched because its
// outcome was not persisted; the health observation decides the result.
func (s *Service) finishRecoveredCandidate(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, candidate *config.Revision) (*Deployment, error) {
	content, err := s.verifiedRevisionContent(candidate)
	if err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "CANDIDATE_UNVERIFIED", err)
	}
	if dep.State != StateVerifying {
		if err := s.repo.Transition(ctx, lease, dep.ID, dep.State, StateVerifying, generation, "", ""); err != nil {
			return nil, err
		}
		dep.State = StateVerifying
	}
	_ = s.controller.Restart(ctx)
	dc, err := ContextFromRendered(content)
	if err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "HEALTH_CONTEXT_INVALID", err)
	}
	report := s.checkHealth(ctx, dc)
	s.recordHealth(ctx, dep, PhaseActive, report)
	desired, _ := s.users.SnapshotDesired(ctx, dep.NodeID)
	if !report.Healthy {
		return s.startRollback(ctx, lease, dep, generation, desired, "RECOVERY_HEALTH_FAILED",
			core.NewErrorf(core.ErrUnavailable, "deployment.Recover", "the recovered health checks failed: %s", strings.Join(report.FailedLayers(), ",")))
	}
	if s.reconciler != nil {
		if _, err := s.reconciler.ReconcileNodeUnderLease(ctx, dep.NodeID, lease); err != nil {
			return s.startRollback(ctx, lease, dep, generation, desired, "RECOVERY_RECONCILE_FAILED", err)
		}
	}
	if err := s.store.MarkReleaseActive(ctx, lease, candidate); err != nil {
		return nil, err
	}
	s.observeEpoch(ctx, dep, dc)
	if err := s.repo.Transition(ctx, lease, dep.ID, StateVerifying, StateActive, generation, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateActive
	s.audit(ctx, audit.OutcomeSuccess, actionPublish, "", dep, "")
	s.logger.Info("recovered deployment activated",
		slog.String("node_id", dep.NodeID), slog.String("deployment_id", dep.ID))
	return dep, nil
}

// completeRecoveredRollback verifies that the previous revision is active
// and completes the rollback.
func (s *Service) completeRecoveredRollback(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, previous *config.Revision) (*Deployment, error) {
	if dep.State != StateRollingBack {
		if err := s.repo.Transition(ctx, lease, dep.ID, dep.State, StateRollingBack, generation, "", ""); err != nil {
			return nil, err
		}
		dep.State = StateRollingBack
	}
	return s.restoreAndVerifyRollback(ctx, lease, dep, generation, previous)
}

// recoverRollback restores a verified previous revision from scratch.
func (s *Service) recoverRollback(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, previous *config.Revision) (*Deployment, error) {
	return s.restoreAndVerifyRollback(ctx, lease, dep, generation, previous)
}

// restoreAndVerifyRollback restores the verified previous revision,
// restarts, and verifies the previous expectations; failure is DEGRADED.
func (s *Service) restoreAndVerifyRollback(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, previous *config.Revision) (*Deployment, error) {
	content, err := s.verifiedRevisionContent(previous)
	if err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "ROLLBACK_REVISION_UNVERIFIED", err)
	}
	if err := s.store.RestoreActive(ctx, lease, previous); err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "ROLLBACK_RESTORE_FAILED", err)
	}
	_ = s.controller.Restart(ctx)
	dc, err := ContextFromRendered(content)
	if err != nil {
		return s.recoverDegrade(ctx, lease, dep, generation, "ROLLBACK_CONTEXT_INVALID", err)
	}
	report := s.checkHealth(ctx, dc)
	s.recordHealth(ctx, dep, PhaseRollback, report)
	if !report.Healthy {
		return s.recoverDegrade(ctx, lease, dep, generation, "ROLLBACK_HEALTH_FAILED",
			core.NewErrorf(core.ErrUnavailable, "deployment.Recover", "the rollback health checks failed: %s", strings.Join(report.FailedLayers(), ",")))
	}
	s.observeEpoch(ctx, dep, dc)
	desired, _ := s.users.SnapshotDesired(ctx, dep.NodeID)
	code := "RECOVERED_ROLLBACK"
	if s.markRollbackDrift(ctx, dep, desired, content) > 0 {
		code = "ROLLED_BACK_WITH_DESIRED_DRIFT"
	}
	if err := s.repo.Transition(ctx, lease, dep.ID, StateRollingBack, StateRolledBack, generation, code, ""); err != nil {
		return nil, err
	}
	dep.State = StateRolledBack
	s.audit(ctx, audit.OutcomeFailure, actionRollback, "", dep, code)
	return dep, nil
}

// recoverDegrade ends a recovery in DEGRADED without overwriting anything.
func (s *Service) recoverDegrade(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, code string, cause error) (*Deployment, error) {
	s.transitionOrLog(ctx, lease, dep, StateDegraded, generation, code, cause.Error())
	s.audit(ctx, audit.OutcomeFailure, actionDegraded, "", dep, code)
	return dep, core.NewErrorf(core.ErrUnavailable, "deployment.Recover", "deployment %s is DEGRADED: %s", dep.ID, code)
}

// activeRevisionIsNewer reports that the node points at a release revision
// that is neither this deployment's candidate nor its previous revision: a
// newer deployment superseded this one.
func (s *Service) activeRevisionIsNewer(ctx context.Context, dep *Deployment, candidate, previous *config.Revision) bool {
	var active sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT active_revision_id FROM nodes WHERE id = ?`, dep.NodeID).Scan(&active); err != nil {
		return false
	}
	if !active.Valid || active.String == "" {
		return false
	}
	if active.String == candidate.ID {
		return false
	}
	if previous != nil && active.String == previous.ID {
		return false
	}
	return true
}

// rejectSuperseded terminates a stale deployment without touching the
// active configuration: a newer deployment already owns the node.
func (s *Service) rejectSuperseded(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64) (*Deployment, error) {
	s.transitionOrLog(ctx, lease, dep, StateRejected, generation, "SUPERSEDED_BY_NEWER_RELEASE",
		"a newer deployment already owns the active configuration")
	s.audit(ctx, audit.OutcomeFailure, actionPublish, "", dep, "SUPERSEDED_BY_NEWER_RELEASE")
	return dep, nil
}
