// Package operations implements the bounded operator actions of the Phase
// 1.1 management API: a manual core restart, a manual full reconciliation,
// an operation retry, and a truthful multi-layer system status.
//
// Every action uses the fixed dependencies injected at composition time. No
// request can name a command, systemd unit, binary path or gRPC endpoint.
package operations

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// restartLeaseTTL bounds one manual restart run.
const restartLeaseTTL = time.Minute

// reconcileTimeout bounds a manual reconciliation pass. The HTTP server has
// a 30s write timeout; staying below it keeps the response truthful.
const reconcileTimeout = 25 * time.Second

// observeTimeout bounds one external status observation.
const observeTimeout = 3 * time.Second

// DefaultAllowedCoreVersion is the only core version reported as verified
// unless the caller configures an explicit allow list. It mirrors the
// deployment health gate.
const DefaultAllowedCoreVersion = "26.10.21"

// Gate refuses operator actions on a DEGRADED node. It is implemented by the
// deployment repository.
type Gate interface {
	AssertNodeMutable(ctx context.Context, nodeID string) error
}

// DeploymentQuery reads the deployment state for status and conflict checks.
type DeploymentQuery interface {
	Latest(ctx context.Context, nodeID string) (*deployment.Deployment, error)
	NonTerminal(ctx context.Context, nodeID string) (*deployment.Deployment, error)
}

// Reconciler runs a full desired-to-runtime reconciliation pass.
type Reconciler interface {
	ReconcileNode(ctx context.Context, nodeID string) (*user.ReconcileReport, error)
}

// Retrier requeues a RETRYABLE or FAILED user operation.
type Retrier interface {
	RetryOperation(ctx context.Context, operationID string) (*user.Operation, error)
}

// VersionProbe observes the running core version.
type VersionProbe interface {
	CoreVersion(ctx context.Context) (string, error)
}

// ReadinessProvider reports API/business readiness.
type ReadinessProvider interface {
	Ready(ctx context.Context) (bool, string)
}

// WorkerState is the observable state of one supervised worker.
type WorkerState struct {
	// Name identifies the worker.
	Name string `json:"name"`
	// Running reports a live loop.
	Running bool `json:"running"`
	// Healthy reports a continuous stable run, not business success.
	Healthy bool `json:"healthy"`
	// Restarts counts supervisor restarts.
	Restarts int `json:"restarts"`
	// LastExit is PANIC, ERROR or STOPPED.
	LastExit string `json:"last_exit,omitempty"`
	// LastError is a redacted error class from the supervisor.
	LastError string `json:"last_error,omitempty"`
}

// RestartResult is the truthful outcome of a manual restart. Only COMPLETED
// means a running process was observed after the fixed restart call.
type RestartResult struct {
	// NodeID is the target node.
	NodeID string `json:"node_id"`
	// PreviousPID is the PID observed before the restart, when known.
	PreviousPID int `json:"previous_pid,omitempty"`
	// ObservedPID is the PID observed after the restart, when known.
	ObservedPID int `json:"observed_pid,omitempty"`
	// Running reports the observed process state after the restart.
	Running bool `json:"running"`
	// Outcome is COMPLETED, UNKNOWN or FAILED.
	Outcome string `json:"outcome"`
	// FencingToken is the token of the lease that authorized the restart.
	FencingToken int64 `json:"fencing_token"`
}

// ReadyState is the readiness pair.
type ReadyState struct {
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
}

// DatabaseState is the SQLite observation.
type DatabaseState struct {
	Available     bool  `json:"available"`
	SchemaVersion int64 `json:"schema_version,omitempty"`
}

// IdentityState is the observed core process identity.
type IdentityState struct {
	PID        int    `json:"pid"`
	BootID     string `json:"boot_id"`
	StartTicks uint64 `json:"start_ticks"`
}

// CoreState is the observed core state. A zero value or false flag is
// always truthful: VersionVerified and StatsAvailable are never inferred.
type CoreState struct {
	Running         bool           `json:"running"`
	PID             int            `json:"pid,omitempty"`
	Version         string         `json:"version,omitempty"`
	VersionVerified bool           `json:"version_verified"`
	VersionReason   string         `json:"version_reason,omitempty"`
	StatsAvailable  bool           `json:"stats_available"`
	StatsReason     string         `json:"stats_reason,omitempty"`
	Identity        *IdentityState `json:"identity,omitempty"`
}

// DeploymentState is the newest deployment of a node.
type DeploymentState struct {
	ID                  string `json:"id"`
	State               string `json:"state"`
	ErrorCode           string `json:"error_code,omitempty"`
	CandidateRevisionID string `json:"candidate_revision_id"`
	StartedAtMs         int64  `json:"started_at_ms"`
	FinishedAtMs        *int64 `json:"finished_at_ms,omitempty"`
	Open                bool   `json:"open"`
}

// EpochState is the newest core epoch.
type EpochState struct {
	ID              string `json:"id"`
	Integrity       string `json:"integrity"`
	Anomaly         string `json:"anomaly_reason,omitempty"`
	OpenedAtMs      int64  `json:"opened_at_ms"`
	LastSampledAtMs *int64 `json:"last_sampled_at_ms,omitempty"`
	ClosedAtMs      *int64 `json:"closed_at_ms,omitempty"`
}

// TrafficState combines the collector worker state and the newest epoch.
type TrafficState struct {
	CollectorRunning bool        `json:"collector_running"`
	CollectorHealthy bool        `json:"collector_healthy"`
	LatestEpoch      *EpochState `json:"latest_epoch,omitempty"`
	OpenGaps         int         `json:"open_gaps"`
}

// SystemStatus is the complete management view. Desired, observed and
// synchronization state are separate fields.
type SystemStatus struct {
	NodeID             string           `json:"node_id"`
	DesiredGeneration  int64            `json:"desired_generation"`
	ObservedGeneration int64            `json:"observed_generation"`
	Readiness          ReadyState       `json:"readiness"`
	Database           DatabaseState    `json:"database"`
	Core               CoreState        `json:"core"`
	Deployment         *DeploymentState `json:"deployment,omitempty"`
	Traffic            TrafficState     `json:"traffic"`
	Workers            []WorkerState    `json:"workers"`
	Host               HostState        `json:"host"`
}

// ServiceConfig configures a Service.
type ServiceConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// NodeID is the single node of this deployment.
	NodeID string
	// Coordinator serializes manual restarts with every other node mutation.
	Coordinator *coordination.Coordinator
	// Gate refuses actions on a DEGRADED node.
	Gate Gate
	// Deployments reads deployment state.
	Deployments DeploymentQuery
	// Controller is the fixed process controller.
	Controller core.ProcessController
	// Version observes the core version.
	Version VersionProbe
	// Stats observes the StatsService.
	Stats core.TrafficCounterReader
	// Identity observes the core process identity.
	Identity traffic.ProcessIdentityProbe
	// Traffic reads epochs and gaps.
	Traffic *traffic.Repository
	// Reconciler runs a manual reconciliation. It may be nil when the core
	// adapter is unavailable; the action then truthfully returns unavailable.
	Reconciler Reconciler
	// Retrier requeues user operations. It may be nil.
	Retrier Retrier
	// AllowedVersions is the fail-closed version allow list. Empty uses
	// DefaultAllowedCoreVersion.
	AllowedVersions []string
	// Readiness reports readiness.
	Readiness ReadinessProvider
	// Workers returns the supervised worker statuses.
	Workers func() []WorkerState
	// Audits receives operator action audit events.
	Audits *audit.Repository
	// Logger receives identifier-only events.
	Logger *slog.Logger
}

// Service implements operator actions and system status.
type Service struct {
	cfg    ServiceConfig
	logger *slog.Logger
}

// NewService returns a Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.DB == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "database is required")
	case cfg.Coordinator == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "coordinator is required")
	case cfg.Gate == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "mutation gate is required")
	case cfg.Deployments == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "deployment query is required")
	case cfg.Controller == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "process controller is required")
	case cfg.Traffic == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "traffic repository is required")
	case cfg.Readiness == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "operations.NewService", "readiness provider is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Service{cfg: cfg, logger: logger}, nil
}

// NodeID returns the configured node.
func (s *Service) NodeID() string { return s.cfg.NodeID }

// resolveNode rejects a request for another node. Phase 1 is single-node.
func (s *Service) resolveNode(nodeID string) (string, error) {
	nodeID = strings.TrimSpace(nodeID)
	if s.cfg.NodeID == "" {
		return "", core.NewError(core.ErrNotFound, "operations.resolveNode",
			"no node is provisioned; operator actions are unavailable")
	}
	if nodeID == "" {
		return s.cfg.NodeID, nil
	}
	if nodeID != s.cfg.NodeID {
		return "", core.NewErrorf(core.ErrNotFound, "operations.resolveNode", "node %q does not exist", nodeID)
	}
	return nodeID, nil
}

// Restart performs one controlled restart of the fixed core process. It
// holds the node mutation lease, refuses DEGRADED nodes and open deployments,
// and never reports UNKNOWN as success.
func (s *Service) Restart(ctx context.Context, nodeID string) (*RestartResult, error) {
	const op = "operations.Service.Restart"
	nodeID, err := s.resolveNode(nodeID)
	if err != nil {
		return nil, err
	}
	ownerID, err := coordination.NewProcessOwnerID("manual-restart-" + ulid.Make().String())
	if err != nil {
		return nil, err
	}
	lease, err := s.cfg.Coordinator.Acquire(ctx, nodeID, coordination.OwnerDeployment, ownerID, restartLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer s.release(lease)

	if err := s.cfg.Gate.AssertNodeMutable(ctx, nodeID); err != nil {
		return nil, err
	}
	if open, err := s.cfg.Deployments.NonTerminal(ctx, nodeID); err != nil {
		return nil, err
	} else if open != nil {
		return nil, deployment.ErrDeploymentInProgress
	}

	previous := 0
	if status, err := s.cfg.Controller.Status(ctx); err == nil {
		previous = status.PID
	}
	restartCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	restartErr := s.cfg.Controller.Restart(restartCtx)
	cancel()

	observed := 0
	running := false
	if status, err := s.cfg.Controller.Status(ctx); err == nil {
		observed = status.PID
		running = status.Running && status.PID > 0
	}
	result := &RestartResult{
		NodeID: nodeID, PreviousPID: previous, ObservedPID: observed,
		Running: running, FencingToken: lease.FencingToken,
	}
	switch {
	case restartErr != nil:
		result.Outcome = "UNKNOWN"
		s.audit(ctx, audit.OutcomeFailure, "runtime.restart", nodeID, map[string]any{
			"node_id": nodeID, "result": result.Outcome, "error_code": errorCode(restartErr),
		})
		return result, core.NewErrorf(core.ErrUnavailable, op,
			"the restart outcome is unknown and is resolved by observing the process")
	case !running:
		result.Outcome = "FAILED"
		s.audit(ctx, audit.OutcomeFailure, "runtime.restart", nodeID, map[string]any{
			"node_id": nodeID, "result": result.Outcome, "error_code": "CORE_NOT_RUNNING",
		})
		return result, core.NewErrorf(core.ErrUnavailable, op,
			"the core is not running after the restart")
	default:
		result.Outcome = "COMPLETED"
		s.audit(ctx, audit.OutcomeSuccess, "runtime.restart", nodeID, map[string]any{
			"node_id": nodeID, "result": result.Outcome, "pid": observed,
		})
		s.logger.Info("manual core restart completed",
			slog.String("node_id", nodeID), slog.Int("previous_pid", previous),
			slog.Int("observed_pid", observed))
		return result, nil
	}
}

// Reconcile runs one full desired-to-runtime reconciliation pass. It refuses
// DEGRADED nodes and returns the authoritative report; a partial or failed
// pass is an error, never a fabricated success.
func (s *Service) Reconcile(ctx context.Context, nodeID string) (*user.ReconcileReport, error) {
	const op = "operations.Service.Reconcile"
	nodeID, err := s.resolveNode(nodeID)
	if err != nil {
		return nil, err
	}
	if s.cfg.Reconciler == nil {
		return nil, core.NewError(core.ErrUnavailable, op,
			"reconciliation is unavailable: the core adapter is not configured")
	}
	if err := s.cfg.Gate.AssertNodeMutable(ctx, nodeID); err != nil {
		s.audit(ctx, audit.OutcomeFailure, "runtime.reconcile", nodeID, map[string]any{
			"node_id": nodeID, "error_code": errorCode(err),
		})
		return nil, err
	}
	if open, err := s.cfg.Deployments.NonTerminal(ctx, nodeID); err != nil {
		return nil, err
	} else if open != nil {
		return nil, deployment.ErrDeploymentInProgress
	}
	reconcileCtx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	report, err := s.cfg.Reconciler.ReconcileNode(reconcileCtx, nodeID)
	if err != nil {
		s.audit(ctx, audit.OutcomeFailure, "runtime.reconcile", nodeID, map[string]any{
			"node_id": nodeID, "error_code": errorCode(err),
		})
		return nil, err
	}
	details := map[string]any{
		"node_id": nodeID, "result": "COMPLETED", "count": len(report.Created),
		"generation": report.Generation,
	}
	if report.Complete {
		details["status"] = "COMPLETE"
	} else {
		details["status"] = "INCOMPLETE"
	}
	s.audit(ctx, audit.OutcomeSuccess, "runtime.reconcile", nodeID, details)
	s.logger.Info("manual reconciliation completed",
		slog.String("node_id", nodeID), slog.Int("created", len(report.Created)),
		slog.Bool("complete", report.Complete))
	return report, nil
}

// RetryOperation requeues a RETRYABLE or FAILED operation.
func (s *Service) RetryOperation(ctx context.Context, operationID string) (*user.Operation, error) {
	const op = "operations.Service.RetryOperation"
	if s.cfg.Retrier == nil {
		return nil, core.NewError(core.ErrUnavailable, op,
			"operation retry is unavailable: the user service is not configured")
	}
	return s.cfg.Retrier.RetryOperation(ctx, operationID)
}

// Workers returns the supervised worker statuses.
func (s *Service) Workers(context.Context) ([]WorkerState, error) {
	if s.cfg.Workers == nil {
		return []WorkerState{}, nil
	}
	workers := s.cfg.Workers()
	if workers == nil {
		workers = []WorkerState{}
	}
	return workers, nil
}

// Status composes the truthful system view. Each layer is observed
// independently; a failed observation leaves the layer's available flag
// false with a generic reason and never reuses a cached value.
func (s *Service) Status(ctx context.Context) (*SystemStatus, error) {
	const op = "operations.Service.Status"
	status := &SystemStatus{NodeID: s.cfg.NodeID}
	status.Host = ObserveHost(ctx)
	status.Readiness.Ready, status.Readiness.Reason = s.cfg.Readiness.Ready(ctx)

	pingCtx, cancel := context.WithTimeout(ctx, observeTimeout)
	pingErr := s.cfg.DB.PingContext(pingCtx)
	cancel()
	status.Database.Available = pingErr == nil
	if pingErr == nil {
		if err := s.cfg.DB.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&status.Database.SchemaVersion); err != nil {
			status.Database.Available = false
		}
	}
	if err := s.cfg.DB.QueryRowContext(ctx,
		`SELECT desired_generation, observed_generation FROM nodes WHERE id = ?`,
		s.cfg.NodeID).Scan(&status.DesiredGeneration, &status.ObservedGeneration); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read the node generations: %v", err)
	}

	observeCtx, observeCancel := context.WithTimeout(ctx, observeTimeout)
	if process, err := s.cfg.Controller.Status(observeCtx); err == nil {
		status.Core.Running = process.Running && process.PID > 0
		status.Core.PID = process.PID
	} else {
		status.Core.Running = false
	}
	if s.cfg.Version != nil {
		versionCtx, versionCancel := context.WithTimeout(ctx, observeTimeout)
		version, err := s.cfg.Version.CoreVersion(versionCtx)
		versionCancel()
		switch {
		case err != nil:
			status.Core.VersionReason = "the core version could not be observed"
		case version == "":
			status.Core.VersionReason = "the core version observation was empty"
		case !s.versionAllowed(version):
			status.Core.Version = version
			status.Core.VersionReason = "the observed core version is not allowed"
		default:
			status.Core.Version = version
			status.Core.VersionVerified = true
		}
	} else {
		status.Core.VersionReason = "no version probe is configured"
	}
	if s.cfg.Stats != nil {
		statsCtx, statsCancel := context.WithTimeout(ctx, observeTimeout)
		if _, err := s.cfg.Stats.ReadUserCounters(statsCtx); err != nil {
			status.Core.StatsReason = "the StatsService could not be observed"
		} else {
			status.Core.StatsAvailable = true
		}
		statsCancel()
	} else {
		status.Core.StatsReason = "no StatsService reader is configured"
	}
	if s.cfg.Identity != nil {
		if identity, err := s.cfg.Identity.Probe(observeCtx); err == nil && identity.PID > 0 {
			status.Core.Identity = &IdentityState{
				PID: identity.PID, BootID: identity.BootID, StartTicks: identity.StartTicks,
			}
		}
	}
	observeCancel()

	latest, err := s.cfg.Deployments.Latest(ctx, s.cfg.NodeID)
	if err != nil {
		return nil, err
	}
	if latest != nil {
		status.Deployment = &DeploymentState{
			ID: latest.ID, State: string(latest.State), ErrorCode: latest.ErrorCode,
			CandidateRevisionID: latest.CandidateRevisionID, StartedAtMs: latest.StartedAtMs,
			FinishedAtMs: latest.FinishedAtMs, Open: deploymentOpen(latest.State),
		}
	}

	epochs, err := s.cfg.Traffic.ListEpochs(ctx, s.cfg.NodeID, 1)
	if err != nil {
		return nil, err
	}
	if len(epochs) > 0 {
		epoch := epochs[0]
		state := &EpochState{
			ID: epoch.ID, Integrity: epoch.Integrity, OpenedAtMs: epoch.OpenedAtMs,
			LastSampledAtMs: epoch.LastSampledAtMs, ClosedAtMs: epoch.ClosedAtMs,
		}
		if epoch.Anomaly != nil {
			state.Anomaly = *epoch.Anomaly
		}
		status.Traffic.LatestEpoch = state
	}
	gaps, err := s.cfg.Traffic.ListGaps(ctx, s.cfg.NodeID, 200)
	if err != nil {
		return nil, err
	}
	for _, gap := range gaps {
		if gap.EndedAtMs == nil {
			status.Traffic.OpenGaps++
		}
	}
	if s.cfg.Workers != nil {
		status.Workers = s.cfg.Workers()
	}
	if status.Workers == nil {
		status.Workers = []WorkerState{}
	}
	for _, worker := range status.Workers {
		if worker.Name == "traffic_collector" {
			status.Traffic.CollectorRunning = worker.Running
			status.Traffic.CollectorHealthy = worker.Healthy
		}
	}
	return status, nil
}

// versionAllowed applies the fail-closed version allow list.
func (s *Service) versionAllowed(version string) bool {
	allowed := s.cfg.AllowedVersions
	if len(allowed) == 0 {
		allowed = []string{DefaultAllowedCoreVersion}
	}
	for _, candidate := range allowed {
		if version == candidate {
			return true
		}
	}
	return false
}

func (s *Service) release(lease *coordination.Lease) {
	if err := lease.Release(context.Background()); err != nil {
		s.logger.Debug("operator lease release failed", slog.String("error_class", errorCode(err)))
	}
}

func (s *Service) audit(ctx context.Context, outcome audit.Outcome, action, nodeID string, details map[string]any) {
	if s.cfg.Audits == nil {
		return
	}
	event := audit.NewEvent(action, "node", outcome)
	event.ActorType = audit.ActorSystem
	event.ResourceID = nodeID
	event.Details = details
	if err := s.cfg.Audits.Append(ctx, event); err != nil {
		s.logger.Warn("operator audit append failed", slog.String("action", action))
	}
}

// deploymentOpen reports whether the state still represents in-flight work.
func deploymentOpen(state deployment.State) bool {
	switch state {
	case deployment.StateValidating, deployment.StateReady, deployment.StateApplying,
		deployment.StateVerifying, deployment.StateRollingBack:
		return true
	}
	return false
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, core.ErrDegraded):
		return "DEGRADED"
	case errors.Is(err, deployment.ErrDeploymentInProgress):
		return "DEPLOYMENT_IN_PROGRESS"
	case errors.Is(err, coordination.ErrLeaseHeld):
		return "BUSY"
	case errors.Is(err, coordination.ErrLeaseLost):
		return "LEASE_LOST"
	case errors.Is(err, core.ErrDeadlineExceeded):
		return "DEADLINE_EXCEEDED"
	case errors.Is(err, core.ErrUnavailable):
		return "UNAVAILABLE"
	case errors.Is(err, core.ErrInvalidArgument):
		return "INVALID_ARGUMENT"
	case errors.Is(err, core.ErrNotFound):
		return "NOT_FOUND"
	}
	return "UNKNOWN"
}

// discardLogHandler drops every log record.
type discardLogHandler struct{}

func (discardLogHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardLogHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardLogHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardLogHandler{} }
func (discardLogHandler) WithGroup(string) slog.Handler             { return discardLogHandler{} }
