package deployment

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
)

// Rollback deploys a selected historical RELEASE revision as a new
// controlled deployment. The selected content is verified against its
// recorded digest and re-validated with the pinned Xray binary before the
// active or runtime file is touched. The normal fencing, controlled restart,
// layered health checks, automatic failure rollback and audit trail apply.
func (s *Service) Rollback(ctx context.Context, req RollbackRequest) (*Deployment, error) {
	const op = "deployment.Service.Rollback"
	if strings.TrimSpace(req.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	if strings.TrimSpace(req.RevisionID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "revision id is required")
	}
	ownerID, err := coordination.NewProcessOwnerID("deployment-rollback-" + ulid.Make().String())
	if err != nil {
		return nil, err
	}
	lease, err := s.coord.AcquireAfterProcessExit(ctx, req.NodeID, coordination.OwnerDeployment,
		ownerID, deploymentLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer s.releaseLease(lease)

	// A verified rollback is the retained operator recovery entry for a
	// DEGRADED node: the current active content is unknown or failed, and
	// restoring a digest-verified, re-validated RELEASE revision is how it is
	// resolved. Every other mutation remains blocked by the gate.
	generation, err := s.users.Generation(ctx, req.NodeID)
	if err != nil {
		return nil, err
	}
	if existing, err := s.repo.NonTerminal(ctx, req.NodeID); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, ErrDeploymentInProgress
	}
	if req.ExpectedActiveHash != "" {
		hash, exists, err := s.store.RuntimeHash(req.NodeID)
		if err != nil {
			return nil, err
		}
		if !exists || hash != req.ExpectedActiveHash {
			return nil, ErrActiveHashMismatch
		}
	}

	revision, err := s.store.FindRevision(ctx, req.RevisionID)
	if err != nil {
		return nil, err
	}
	if revision.NodeID != req.NodeID {
		// Never disclose whether another node owns the requested revision.
		return nil, core.NewErrorf(core.ErrNotFound, op, "revision %q does not exist on node %q",
			req.RevisionID, req.NodeID)
	}
	if revision.Kind != config.KindRelease || revision.State == config.StateRejected {
		return nil, ErrInvalidRollbackRevision
	}
	content, err := s.verifiedRevisionContent(revision)
	if err != nil {
		return nil, err
	}
	active, err := s.store.ActiveRelease(ctx, req.NodeID)
	if err != nil {
		return nil, err
	}
	if active != nil && active.ID == revision.ID {
		return nil, ErrRollbackToActive
	}
	snapshot, err := s.users.SnapshotDesired(ctx, req.NodeID)
	if err != nil {
		return nil, err
	}
	if snapshot.Generation != generation {
		return nil, core.NewErrorf(core.ErrInternal, op, "the desired generation moved while snapshotting")
	}

	dep := &Deployment{
		ID: ulid.Make().String(), NodeID: req.NodeID,
		CandidateRevisionID: revision.ID, ExpectedActiveHash: req.ExpectedActiveHash,
		State: StateValidating,
	}
	if active != nil {
		dep.PreviousRevisionID = active.ID
	}
	if err := s.repo.Create(ctx, lease, dep, generation); err != nil {
		return nil, err
	}
	if dep.PreviousRevisionID != "" {
		if err := s.repo.SetPrevious(ctx, lease, dep.ID, dep.PreviousRevisionID, generation); err != nil {
			return nil, err
		}
	}

	// Re-validate the selected content now: a historical revision may have
	// been published by an older build, and rollback must never activate
	// unverified bytes.
	validateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	path, cleanup, candidateErr := config.WriteValidationCandidate(content)
	var (
		report      core.ValidationReport
		validateErr = candidateErr
	)
	if candidateErr == nil {
		report, validateErr = s.validator.Validate(validateCtx, path, renderedSecrets(content))
		cleanup()
	}
	cancel()
	if validateErr != nil || !report.Valid {
		code := "VALIDATION_FAILED"
		detail := "the selected revision is not valid"
		if validateErr != nil {
			code = "VALIDATION_UNAVAILABLE"
			detail = validateErr.Error()
		} else if len(report.Errors) > 0 {
			detail = strings.Join(report.Errors, "; ")
		}
		s.transitionOrLog(ctx, lease, dep, StateRejected, generation, code, detail)
		s.audit(ctx, audit.OutcomeFailure, actionRollback, req.RequestID, dep, code)
		if validateErr != nil {
			return dep, validateErr
		}
		return dep, core.NewErrorf(config.ErrValidationFailed, op, "%s", detail)
	}
	if err := s.repo.Transition(ctx, lease, dep.ID, StateValidating, StateReady, generation, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateReady

	previousPID := s.currentPID(ctx)
	if err := s.repo.Transition(ctx, lease, dep.ID, StateReady, StateApplying, generation, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateApplying

	_, previous, err := s.store.ActivateExistingRevision(ctx, lease, revision)
	if err != nil {
		// The transaction rolled back, but the active file may have been
		// replaced before the commit failed. Restore the revision that was
		// active when the rollback started; when there is none, DEGRADED is
		// the honest outcome.
		fallback := previous
		if fallback == nil {
			fallback = active
		}
		return s.failAfterApply(ctx, lease, dep, Request{NodeID: req.NodeID, RequestID: req.RequestID},
			generation, snapshot, fallback, "ACTIVATION_FAILED", err)
	}
	if previous != nil {
		dep.PreviousRevisionID = previous.ID
		if err := s.repo.SetPrevious(ctx, lease, dep.ID, previous.ID, generation); err != nil {
			return nil, err
		}
	}

	if err := s.repo.AssertOwnership(ctx, lease, generation, dep.NodeID, revision.ID); err != nil {
		return nil, err
	}
	_ = s.controller.Restart(ctx)
	if err := s.repo.AssertOwnership(ctx, lease, generation, dep.NodeID, revision.ID); err != nil {
		return nil, err
	}
	if err := s.repo.Transition(ctx, lease, dep.ID, StateApplying, StateVerifying, generation, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateVerifying

	healthContext, err := ContextFromRendered(content)
	if err != nil {
		return s.startRollback(ctx, lease, dep, generation, snapshot, "HEALTH_CONTEXT_INVALID", err)
	}
	healthContext.PreviousPID = previousPID
	healthReport := s.checkHealth(ctx, healthContext)
	s.recordHealth(ctx, dep, PhaseActive, healthReport)
	if !healthReport.Healthy {
		return s.startRollback(ctx, lease, dep, generation, snapshot, "HEALTH_FAILED",
			core.NewErrorf(core.ErrUnavailable, op, "the health checks failed: %s",
				strings.Join(healthReport.FailedLayers(), ",")))
	}

	// A rollback restores the selected historical content. Desired users that
	// the revision does not contain are marked DRIFTED; ACTIVE never claims
	// that the current desired state is in sync.
	code := ""
	if s.markRollbackDrift(ctx, dep, snapshot, content) > 0 {
		code = "ACTIVE_WITH_DESIRED_DRIFT"
	}
	s.observeEpoch(ctx, dep, healthContext)

	if err := s.repo.TransitionActive(ctx, lease, dep.ID, StateVerifying, generation,
		dep.NodeID, revision.ID, code, ""); err != nil {
		return nil, err
	}
	dep.State = StateActive
	dep.ErrorCode = code
	s.audit(ctx, audit.OutcomeSuccess, actionRollback, req.RequestID, dep, code)
	s.logger.Info("configuration rolled back to a selected release",
		slog.String("node_id", dep.NodeID), slog.String("deployment_id", dep.ID),
		slog.String("revision_id", revision.ID), slog.Int64("generation", generation))
	return dep, nil
}

// renderedSecrets collects the credential values of a rendered configuration
// so the validator can redact them from its output. They never leave the
// function otherwise.
func renderedSecrets(content []byte) []string {
	var document struct {
		Inbounds []struct {
			Settings struct {
				Clients []struct {
					Password string `json:"password"`
					ID       string `json:"id"`
				} `json:"clients"`
				Users []struct {
					Password string `json:"password"`
					ID       string `json:"id"`
				} `json:"users"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(content, &document); err != nil {
		return nil
	}
	var secrets []string
	for _, inbound := range document.Inbounds {
		for _, user := range inbound.Settings.Clients {
			if user.Password != "" {
				secrets = append(secrets, user.Password)
			}
			if user.ID != "" {
				secrets = append(secrets, user.ID)
			}
		}
		for _, user := range inbound.Settings.Users {
			if user.Password != "" {
				secrets = append(secrets, user.Password)
			}
			if user.ID != "" {
				secrets = append(secrets, user.ID)
			}
		}
	}
	return secrets
}
