package deployment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/health"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// HealthChecker runs the layered health checks.
type HealthChecker interface {
	Check(ctx context.Context, dc health.DeploymentContext) health.HealthReport
}

// Reconciler reconciles the desired users into the runtime. The deployment
// already holds the node mutation lease for its whole lifetime, so it calls
// the under-lease form instead of acquiring a second, conflicting lease.
type Reconciler interface {
	ReconcileNodeUnderLease(ctx context.Context, nodeID string, lease *coordination.Lease) (*user.ReconcileReport, error)
}

// EpochObserver opens the traffic epoch of the new core process.
type EpochObserver interface {
	Observe(ctx context.Context, nodeID string, identity core.CoreProcessIdentity, orderlyPrevious, lastSampleFailed bool) (*traffic.Epoch, error)
}

// Service publishes configuration releases and recovers interrupted ones.
type Service struct {
	db         *sql.DB
	repo       *Repository
	store      *config.Store
	renderer   config.Renderer
	validator  config.Validator
	coord      *coordination.Coordinator
	users      *user.Repository
	reconciler Reconciler
	health     HealthChecker
	controller core.ProcessController
	identity   traffic.ProcessIdentityProbe
	epochs     EpochObserver
	audits     *audit.Repository
	logger     *slog.Logger

	// healthRetryInterval and healthRetryTimeout bound the retry of health
	// layers that are transiently unavailable right after a controlled
	// restart (the gRPC channel reconnects to the new process). They are
	// fields so tests can shorten them; production uses the defaults.
	healthRetryInterval time.Duration
	healthRetryTimeout  time.Duration

	// Test seams at the fencing boundaries; nil in production.
	beforeRestartHook func() error
	afterRestartHook  func() error
	beforeHealthHook  func() error
}

const (
	// defaultHealthRetryInterval is the pause between transient health
	// retries.
	defaultHealthRetryInterval = 200 * time.Millisecond
	// defaultHealthRetryTimeout bounds the transient health retry window.
	defaultHealthRetryTimeout = 15 * time.Second
)

// ServiceConfig configures a Service.
type ServiceConfig struct {
	DB          *sql.DB
	Store       *config.Store
	Renderer    config.Renderer
	Validator   config.Validator
	Coordinator *coordination.Coordinator
	Users       *user.Repository
	Reconciler  Reconciler
	Health      HealthChecker
	Controller  core.ProcessController
	Identity    traffic.ProcessIdentityProbe
	Epochs      EpochObserver
	Audits      *audit.Repository
	Logger      *slog.Logger
}

// NewService returns a deployment service.
func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.DB == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "database is required")
	case cfg.Store == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "revision store is required")
	case cfg.Renderer == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "renderer is required")
	case cfg.Validator == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "validator is required")
	case cfg.Coordinator == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "coordinator is required")
	case cfg.Users == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "user repository is required")
	case cfg.Health == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "health checker is required")
	case cfg.Controller == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "process controller is required")
	case cfg.Identity == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "process identity probe is required")
	case cfg.Epochs == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "deployment.NewService", "epoch observer is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Service{
		db: cfg.DB, repo: NewRepository(cfg.DB), store: cfg.Store, renderer: cfg.Renderer,
		validator: cfg.Validator, coord: cfg.Coordinator, users: cfg.Users,
		reconciler: cfg.Reconciler, health: cfg.Health, controller: cfg.Controller,
		identity: cfg.Identity, epochs: cfg.Epochs, audits: cfg.Audits, logger: logger,
		healthRetryInterval: defaultHealthRetryInterval,
		healthRetryTimeout:  defaultHealthRetryTimeout,
	}, nil
}

// Publish validates and publishes the current desired state of a node.
func (s *Service) Publish(ctx context.Context, req Request) (*Deployment, error) {
	const op = "deployment.Service.Publish"
	if strings.TrimSpace(req.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	ownerID, err := coordination.NewProcessOwnerID("deployment-" + ulid.Make().String())
	if err != nil {
		return nil, err
	}
	lease, err := s.coord.AcquireAfterProcessExit(ctx, req.NodeID, coordination.OwnerDeployment,
		ownerID, deploymentLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer s.releaseLease(lease)

	// A node whose latest deployment ended DEGRADED has unknown active
	// content. Publishing over it would erase the evidence and could make an
	// unverified configuration appear authoritative.
	if err := s.repo.AssertNodeMutable(ctx, req.NodeID); err != nil {
		return nil, err
	}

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

	snapshot, err := s.users.SnapshotDesired(ctx, req.NodeID)
	if err != nil {
		return nil, err
	}
	if snapshot.Generation != generation {
		return nil, core.NewErrorf(core.ErrInternal, op, "the desired generation moved while snapshotting")
	}
	rendered, err := s.renderer.Render(snapshot.Config)
	if err != nil {
		return nil, err
	}
	renderedDigest := sha256Hex(rendered.Content)

	// Publication is idempotent per desired generation: a replayed publish
	// reuses the deterministic revision and returns the existing deployment
	// instead of inserting a conflicting revision row.
	var prepared *config.PreparedRevision
	var revision *config.Revision
	existing, err := s.store.FindReleaseRevision(ctx, req.NodeID, generation)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.ContentSHA256 != renderedDigest {
			return nil, config.ErrRevisionConflict
		}
		if existingDeployment, err := s.repo.DeploymentForRevision(ctx, existing.ID); err != nil {
			return nil, err
		} else if existingDeployment != nil {
			return existingDeployment, nil
		}
		if existing.State != config.StateActive {
			return nil, core.NewErrorf(config.ErrRevisionConflict, op,
				"an unfinished release revision already exists for generation %d", generation)
		}
		revision = existing
		prepared = &config.PreparedRevision{
			NodeID: req.NodeID, Generation: generation, Kind: config.KindRelease,
			TempPath: existing.ContentPath, FinalPath: existing.ContentPath,
			SHA256: existing.ContentSHA256,
		}
	} else {
		prepared, err = s.store.Prepare(ctx, config.PrepareRequest{
			NodeID: req.NodeID, Generation: generation, Kind: config.KindRelease, Content: rendered.Content,
		})
		if err != nil {
			return nil, err
		}
		revision, err = s.store.InsertPreparedRevision(ctx, lease, prepared, config.StateValidated)
		if err != nil {
			_ = removeTemp(prepared.TempPath)
			return nil, err
		}
	}
	cleanupTemp := func() {
		// A reused published revision points at the final file: never
		// delete it on an error path.
		if prepared.TempPath != prepared.FinalPath {
			_ = removeTemp(prepared.TempPath)
		}
	}
	dep := &Deployment{
		ID: ulid.Make().String(), NodeID: req.NodeID, CandidateRevisionID: revision.ID,
		ExpectedActiveHash: req.ExpectedActiveHash, State: StateValidating,
	}
	if err := s.repo.Create(ctx, lease, dep, generation); err != nil {
		cleanupTemp()
		return nil, err
	}

	// VALIDATING -> READY (or REJECTED).
	validateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	report, validateErr := s.validator.Validate(validateCtx, prepared.TempPath, snapshotSecrets(snapshot.Config))
	cancel()
	if validateErr != nil || !report.Valid {
		cleanupTemp()
		_ = s.store.SetRevisionState(ctx, lease, revision.ID, config.StateRejected)
		detail := "validation could not run"
		if validateErr != nil {
			detail = validateErr.Error()
		} else if len(report.Errors) > 0 {
			detail = strings.Join(report.Errors, "; ")
		}
		s.transitionOrLog(ctx, lease, dep, StateRejected, generation, "VALIDATION_FAILED", detail)
		s.audit(ctx, audit.OutcomeFailure, actionPublish, req.RequestID, dep, "VALIDATION_FAILED")
		return dep, core.NewErrorf(config.ErrValidationFailed, op, "%s", detail)
	}
	if err := s.repo.Transition(ctx, lease, dep.ID, StateValidating, StateReady, generation, "", ""); err != nil {
		cleanupTemp()
		return nil, err
	}
	dep.State = StateReady

	previousPID := s.currentPID(ctx)
	if err := s.repo.Transition(ctx, lease, dep.ID, StateReady, StateApplying, generation, "", ""); err != nil {
		cleanupTemp()
		return nil, err
	}
	dep.State = StateApplying

	activated, previous, err := s.store.ActivatePreparedRevision(ctx, lease, revision.ID, prepared)
	if err != nil {
		// The active file may or may not have been replaced; do not assume
		// either way. A verified previous revision is the only safe restore.
		return s.failAfterApply(ctx, lease, dep, req, generation, snapshot, previous, "ACTIVATION_FAILED", err)
	}
	_ = activated
	if previous != nil {
		if err := s.repo.SetPrevious(ctx, lease, dep.ID, previous.ID, generation); err != nil {
			return nil, err
		}
		dep.PreviousRevisionID = previous.ID
	}

	if s.beforeRestartHook != nil {
		if err := s.beforeRestartHook(); err != nil {
			return nil, err
		}
	}
	// Pre-restart ownership proof: a stale owner must not dispatch a
	// systemd restart after a newer owner took the node over. The check is a
	// point-in-time proof; a lease that expires immediately afterwards can
	// still race the systemctl call, which is why the post-restart proof and
	// the final CAS below exist as detection and convergence.
	if err := s.repo.AssertOwnership(ctx, lease, generation, dep.NodeID, revision.ID); err != nil {
		return nil, err
	}

	// The restart outcome is not judged here: the real identity and health
	// below decide what happened.
	restartErr := s.controller.Restart(ctx)
	s.recordRestartCheck(ctx, dep, restartErr)

	if s.afterRestartHook != nil {
		if err := s.afterRestartHook(); err != nil {
			return nil, err
		}
	}
	// Post-restart ownership proof: if another owner completed a deployment
	// while this worker restarted, its state is authoritative; this worker
	// never interprets the result as its own.
	if err := s.repo.AssertOwnership(ctx, lease, generation, dep.NodeID, revision.ID); err != nil {
		return nil, err
	}

	if err := s.repo.Transition(ctx, lease, dep.ID, StateApplying, StateVerifying, generation, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateVerifying
	if s.beforeHealthHook != nil {
		if err := s.beforeHealthHook(); err != nil {
			return nil, err
		}
	}

	healthContext, err := contextFromRendered(rendered.Content)
	if err != nil {
		return s.startRollback(ctx, lease, dep, generation, snapshot, "HEALTH_CONTEXT_INVALID", err)
	}
	healthContext.PreviousPID = previousPID
	healthReport := s.checkHealth(ctx, healthContext)
	s.recordHealth(ctx, dep, PhaseActive, healthReport)
	if !healthReport.Healthy {
		return s.startRollback(ctx, lease, dep, generation, snapshot, "HEALTH_FAILED",
			core.NewErrorf(core.ErrUnavailable, op, "the health checks failed: %s", strings.Join(healthReport.FailedLayers(), ",")))
	}
	if s.reconciler != nil {
		if _, err := s.reconciler.ReconcileNodeUnderLease(ctx, req.NodeID, lease); err != nil {
			return s.startRollback(ctx, lease, dep, generation, snapshot, "RECONCILE_FAILED", err)
		}
	}
	s.observeEpoch(ctx, dep, healthContext)

	if err := s.repo.TransitionActive(ctx, lease, dep.ID, StateVerifying, generation,
		dep.NodeID, revision.ID, "", ""); err != nil {
		return nil, err
	}
	dep.State = StateActive
	s.audit(ctx, audit.OutcomeSuccess, actionPublish, req.RequestID, dep, "")
	s.logger.Info("configuration release activated",
		slog.String("node_id", dep.NodeID), slog.String("deployment_id", dep.ID),
		slog.Int64("generation", generation))
	return dep, nil
}

// failAfterApply handles an activation error without assuming the active
// file state: a verified previous revision is restored when one exists,
// otherwise the deployment is DEGRADED.
func (s *Service) failAfterApply(ctx context.Context, lease *coordination.Lease, dep *Deployment, req Request, generation int64, snapshot *user.DesiredSnapshot, previous *config.Revision, code string, cause error) (*Deployment, error) {
	if previous != nil {
		dep.PreviousRevisionID = previous.ID
		_ = s.repo.SetPrevious(ctx, lease, dep.ID, previous.ID, generation)
	}
	return s.startRollback(ctx, lease, dep, generation, snapshot, code, cause)
}

// startRollback moves the deployment into ROLLING_BACK and restores the
// previous verified revision. Any failure ends in DEGRADED.
func (s *Service) startRollback(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, desired *user.DesiredSnapshot, code string, cause error) (*Deployment, error) {
	if err := s.repo.Transition(ctx, lease, dep.ID, dep.State, StateRollingBack, generation, code, cause.Error()); err != nil {
		return nil, err
	}
	dep.State = StateRollingBack

	if dep.PreviousRevisionID == "" {
		return s.degrade(ctx, lease, dep, generation, code, cause)
	}
	previous, err := s.store.FindRevision(ctx, dep.PreviousRevisionID)
	if err != nil {
		return s.degrade(ctx, lease, dep, generation, code, err)
	}
	content, err := s.verifiedRevisionContent(previous)
	if err != nil {
		return s.degrade(ctx, lease, dep, generation, "ROLLBACK_REVISION_UNVERIFIED", err)
	}
	previousPID := s.currentPID(ctx)
	if err := s.store.RestoreActive(ctx, lease, previous); err != nil {
		return s.degrade(ctx, lease, dep, generation, "ROLLBACK_RESTORE_FAILED", err)
	}
	_ = s.controller.Restart(ctx)
	rollbackContext, err := contextFromRendered(content)
	if err != nil {
		return s.degrade(ctx, lease, dep, generation, "ROLLBACK_CONTEXT_INVALID", err)
	}
	rollbackContext.PreviousPID = previousPID
	report := s.checkHealth(ctx, rollbackContext)
	s.recordHealth(ctx, dep, PhaseRollback, report)
	if !report.Healthy {
		return s.degrade(ctx, lease, dep, generation, "ROLLBACK_HEALTH_FAILED",
			core.NewErrorf(core.ErrUnavailable, "deployment.rollback", "the rollback health checks failed: %s", strings.Join(report.FailedLayers(), ",")))
	}
	s.observeEpoch(ctx, dep, rollbackContext)
	drifted := s.markRollbackDrift(ctx, dep, desired, content)
	if drifted > 0 {
		code = "ROLLED_BACK_WITH_DESIRED_DRIFT"
	}
	if err := s.repo.Transition(ctx, lease, dep.ID, StateRollingBack, StateRolledBack, generation, code, cause.Error()); err != nil {
		return nil, err
	}
	dep.State = StateRolledBack
	s.audit(ctx, audit.OutcomeFailure, actionRollback, "", dep, code)
	return dep, cause
}

// degrade ends the deployment without a usable active configuration.
func (s *Service) degrade(ctx context.Context, lease *coordination.Lease, dep *Deployment, generation int64, code string, cause error) (*Deployment, error) {
	s.transitionOrLog(ctx, lease, dep, StateDegraded, generation, code, cause.Error())
	s.audit(ctx, audit.OutcomeFailure, actionDegraded, "", dep, code)
	return dep, core.NewErrorf(core.ErrUnavailable, "deployment.degrade", "deployment %s is DEGRADED: %s", dep.ID, code)
}

// transitionOrLog transitions a deployment and only logs a failure: it is
// used on error paths where the original failure is the primary result.
func (s *Service) transitionOrLog(ctx context.Context, lease *coordination.Lease, dep *Deployment, to State, generation int64, code, message string) {
	if err := s.repo.Transition(ctx, lease, dep.ID, dep.State, to, generation, code, message); err != nil {
		s.logger.Warn("deployment transition failed",
			slog.String("deployment_id", dep.ID), slog.String("to", string(to)), slog.String("error", err.Error()))
		return
	}
	dep.State = to
}

// currentPID observes the current core PID for the health PID-change check.
func (s *Service) currentPID(ctx context.Context) int {
	status, err := s.controller.Status(ctx)
	if err != nil {
		return 0
	}
	return status.PID
}

// recordRestartCheck records the restart outcome as an observation note. A
// timeout/unknown outcome is never recorded as success or failure.
func (s *Service) recordRestartCheck(ctx context.Context, dep *Deployment, restartErr error) {
	check := Check{DeploymentID: dep.ID, Phase: PhaseActive, CheckType: "restart", Status: "PASS", DurationMS: 0}
	if restartErr != nil {
		check.Status = "SKIP"
		check.Detail = "the restart outcome is unknown; it is resolved by the real identity and health observation"
	}
	if err := s.repo.AddCheck(ctx, check); err != nil {
		s.logger.Warn("deployment check recording failed", slog.String("error", err.Error()))
	}
}

// checkHealth runs the layered checks and retries only a report whose
// failures are limited to transiently unavailable runtime layers. A
// controlled restart replaces the core process, so the persistent gRPC
// channel can observe a broken pipe or a refused connection and the new
// process may still be binding its listeners for a short moment; treating
// that as a configuration failure would roll back a healthy release.
// Genuine failures (process, version, protocol canary) roll back immediately.
func (s *Service) checkHealth(ctx context.Context, dc health.DeploymentContext) health.HealthReport {
	report := s.health.Check(ctx, dc)
	if report.Healthy || !transientHealthFailure(report) {
		return report
	}
	interval := s.healthRetryInterval
	if interval <= 0 {
		interval = defaultHealthRetryInterval
	}
	timeout := s.healthRetryTimeout
	if timeout <= 0 {
		timeout = defaultHealthRetryTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return report
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		select {
		case <-ctx.Done():
			return report
		case <-time.After(wait):
		}
		report = s.health.Check(ctx, dc)
		if report.Healthy || !transientHealthFailure(report) {
			return report
		}
	}
}

// transientHealthFailure reports whether every failed layer is one that can
// be temporarily unavailable while the restarted core binds listeners and
// its gRPC API settles. A layer that stays failed through the retry window
// still causes a rollback.
func transientHealthFailure(report health.HealthReport) bool {
	if len(report.Results) == 0 {
		return true
	}
	for _, result := range report.Results {
		if result.Passed {
			continue
		}
		switch result.Name {
		case "api", "stats", "runtime", "listeners":
			// Transient until the new process has bound its listeners and
			// serves gRPC. A listener that stays missing through the retry
			// window still rolls back.
		case "canary":
			// A connection-level handshake failure is possible while the new
			// process is still starting. A certificate trust or signature
			// failure is a genuine configuration failure and is never
			// retried.
			detail := strings.ToLower(result.Detail)
			if strings.Contains(detail, "certificate") || strings.Contains(detail, "x509") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// recordHealth records every layer result of a health report.
func (s *Service) recordHealth(ctx context.Context, dep *Deployment, phase CheckPhase, report health.HealthReport) {
	for _, result := range report.Results {
		status := "PASS"
		if !result.Passed {
			status = "FAIL"
		}
		check := Check{
			DeploymentID: dep.ID, Phase: phase, CheckType: result.Name,
			Status: status, DurationMS: result.Duration.Milliseconds(), Detail: result.Detail,
		}
		if err := s.repo.AddCheck(ctx, check); err != nil {
			s.logger.Warn("deployment check recording failed", slog.String("error", err.Error()))
		}
	}
}

// observeEpoch opens the traffic epoch of the restarted core. A failure is
// recorded but does not change the configuration verdict: traffic
// accounting is a separate, honestly reported dimension, and the caller
// never assumes continuity across the restart.
func (s *Service) observeEpoch(ctx context.Context, dep *Deployment, dc health.DeploymentContext) {
	identity, err := s.identity.Probe(ctx)
	status := "PASS"
	detail := ""
	if err == nil {
		// Not an orderly final sample: the old epoch closes INCOMPLETE with
		// a gap, because no pre-stop sample was taken.
		_, err = s.epochs.Observe(ctx, dep.NodeID, identity, false, false)
	}
	if err != nil {
		status = "FAIL"
		detail = "the traffic epoch could not be opened; continuity is not assumed"
	}
	if addErr := s.repo.AddCheck(ctx, Check{
		DeploymentID: dep.ID, Phase: PhaseActive, CheckType: "traffic_epoch",
		Status: status, Detail: detail,
	}); addErr != nil {
		s.logger.Warn("deployment check recording failed", slog.String("error", addErr.Error()))
	}
}

// verifiedRevisionContent reads a revision file and verifies its digest.
func (s *Service) verifiedRevisionContent(revision *config.Revision) ([]byte, error) {
	content, err := readFile(revision.ContentPath)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "deployment.verifiedRevisionContent", "read the revision file: %v", err)
	}
	digest := sha256Hex(content)
	if digest != revision.ContentSHA256 {
		return nil, core.NewError(core.ErrUnavailable, "deployment.verifiedRevisionContent",
			"the revision file does not match its recorded digest")
	}
	return content, nil
}

// audit appends a deployment audit event without credential material.
func (s *Service) audit(ctx context.Context, outcome audit.Outcome, action, requestID string, dep *Deployment, code string) {
	if s.audits == nil {
		return
	}
	event := audit.NewEvent(action, "deployment", outcome)
	event.ActorType = audit.ActorSystem
	event.ResourceID = dep.ID
	event.RequestID = requestID
	event.Details = map[string]any{
		"node_id": dep.NodeID, "state": string(dep.State), "error_code": code,
	}
	if err := s.audits.Append(ctx, event); err != nil {
		s.logger.Warn("deployment audit append failed", slog.String("error", err.Error()))
	}
}

func (s *Service) releaseLease(lease *coordination.Lease) {
	if err := lease.Release(context.Background()); err != nil {
		s.logger.Debug("deployment lease release failed", slog.String("error", err.Error()))
	}
}

// contextFromRendered builds the health expectations from the rendered
// configuration itself: the published bytes are what the runtime must
// expose, so health never verifies a different desired state.
func contextFromRendered(content []byte) (health.DeploymentContext, error) {
	var parsed struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Listen   string `json:"listen"`
			Port     uint32 `json:"port"`
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(content, &parsed); err != nil {
		return health.DeploymentContext{}, err
	}
	dc := health.DeploymentContext{}
	for _, inbound := range parsed.Inbounds {
		if inbound.Tag == "api" {
			continue
		}
		expectation := health.InboundExpectation{
			Tag: inbound.Tag,
			Listeners: []health.ListenerExpectation{{
				Address: inbound.Listen, Port: inbound.Port,
			}},
		}
		for _, client := range inbound.Settings.Clients {
			expectation.RuntimeKeys = append(expectation.RuntimeKeys, client.Email)
		}
		dc.Inbounds = append(dc.Inbounds, expectation)
	}
	return dc, nil
}

// markRollbackDrift records the desired users that the restored previous
// revision does not contain. ROLLED_BACK only means the previous revision
// is active; it never claims that the current desired state is restored.
// The affected credentials become DRIFTED so the next reconciliation
// converges them, and the drift survives in the deployment checks.
func (s *Service) markRollbackDrift(ctx context.Context, dep *Deployment, desired *user.DesiredSnapshot, previousContent []byte) int {
	if desired == nil {
		_ = s.repo.AddCheck(ctx, Check{
			DeploymentID: dep.ID, Phase: PhaseRollback, CheckType: "desired_drift",
			Status: "SKIP", Detail: "the desired state could not be read; drift is unknown",
		})
		return 0
	}
	wanted := desiredRuntimeKeys(desired)
	restored := renderedRuntimeKeys(previousContent)
	var missing []string
	for key := range wanted {
		if !restored[key] {
			missing = append(missing, key)
		}
	}
	wantedInbounds := desiredInboundTags(desired)
	restoredInbounds := renderedInboundTags(previousContent)
	var missingInbounds []string
	for tag := range wantedInbounds {
		if !restoredInbounds[tag] {
			missingInbounds = append(missingInbounds, tag)
		}
	}
	if len(missing) == 0 && len(missingInbounds) == 0 {
		_ = s.repo.AddCheck(ctx, Check{
			DeploymentID: dep.ID, Phase: PhaseRollback, CheckType: "desired_drift",
			Status: "PASS", Detail: "the restored revision contains every desired runtime key and inbound tag",
		})
		return 0
	}
	if len(missing) > 0 {
		if err := s.users.MarkRuntimeMissing(ctx, missing); err != nil {
			_ = s.repo.AddCheck(ctx, Check{
				DeploymentID: dep.ID, Phase: PhaseRollback, CheckType: "desired_drift",
				Status: "FAIL", Detail: "the desired users missing from the restored revision could not be marked DRIFTED",
			})
			return len(missing) + len(missingInbounds)
		}
	}
	_ = s.repo.AddCheck(ctx, Check{
		DeploymentID: dep.ID, Phase: PhaseRollback, CheckType: "desired_drift",
		Status: "FAIL", Detail: "the restored revision is missing desired users or inbound tags; missing users are marked DRIFTED for reconciliation",
	})
	return len(missing) + len(missingInbounds)
}

// desiredInboundTags lists every enabled desired inbound tag.
func desiredInboundTags(desired *user.DesiredSnapshot) map[string]bool {
	tags := map[string]bool{}
	for _, inbound := range desired.Config.Inbounds {
		if inbound.Enabled {
			tags[inbound.Tag] = true
		}
	}
	return tags
}

// renderedInboundTags lists the non-api inbound tags of a rendered config.
func renderedInboundTags(content []byte) map[string]bool {
	tags := map[string]bool{}
	var parsed struct {
		Inbounds []struct {
			Tag string `json:"tag"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(content, &parsed); err != nil {
		return tags
	}
	for _, inbound := range parsed.Inbounds {
		if inbound.Tag != "api" {
			tags[inbound.Tag] = true
		}
	}
	return tags
}

// desiredRuntimeKeys lists every enabled desired runtime key.
func desiredRuntimeKeys(desired *user.DesiredSnapshot) map[string]bool {
	keys := map[string]bool{}
	for _, inbound := range desired.Config.Inbounds {
		for _, u := range inbound.Users {
			if u.Enabled {
				keys[u.RuntimeKey] = true
			}
		}
	}
	return keys
}

// renderedRuntimeKeys lists the client emails of a rendered configuration.
func renderedRuntimeKeys(content []byte) map[string]bool {
	keys := map[string]bool{}
	var parsed struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(content, &parsed); err != nil {
		return keys
	}
	for _, inbound := range parsed.Inbounds {
		if inbound.Tag == "api" {
			continue
		}
		for _, client := range inbound.Settings.Clients {
			keys[client.Email] = true
		}
	}
	return keys
}

// snapshotSecrets collects the credentials of the snapshot for validator
// output redaction. They never leave this function.
func snapshotSecrets(desired core.DesiredConfig) []string {
	var secrets []string
	for _, inbound := range desired.Inbounds {
		for _, user := range inbound.Users {
			if user.Credential.Secret != "" {
				secrets = append(secrets, user.Credential.Secret)
			}
		}
	}
	return secrets
}

// readFile is a thin seam over os.ReadFile.
func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

// removeTemp removes a prepared candidate, ignoring absence.
func removeTemp(path string) error {
	if path == "" {
		return nil
	}
	return os.Remove(path)
}

// sha256Hex returns the hex SHA-256 of content.
func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// discardLogHandler drops every log record.
type discardLogHandler struct{}

func (discardLogHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardLogHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardLogHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardLogHandler{} }
func (discardLogHandler) WithGroup(string) slog.Handler             { return discardLogHandler{} }
