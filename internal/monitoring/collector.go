package monitoring

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/traffic"
)

// WorkerHealth is one supervised worker observation.
type WorkerHealth struct {
	Name      string
	Running   bool
	Healthy   bool
	LastError string
}

// DeploymentHealth is one nonterminal or degraded deployment.
type DeploymentHealth struct {
	ID          string
	State       string
	StartedAtMs int64
}

// GapHealth is one open traffic gap.
type GapHealth struct {
	ID          string
	Reason      string
	RuntimeKey  string
	StartedAtMs int64
}

// Snapshot is the complete set of inputs of one collection pass. It never
// contains an HTTP liveness result.
type Snapshot struct {
	CoreObserved    bool
	CoreRunning     bool
	CoreError       string
	ReadinessReady  bool
	ReadinessReason string
	Workers         []WorkerHealth
	Deployments     []DeploymentHealth
	Gaps            []GapHealth
}

// SnapshotSource observes one node. It must not block indefinitely.
type SnapshotSource interface {
	Snapshot(ctx context.Context, nodeID string) (Snapshot, error)
}

// Collector turns a snapshot into normalized, deduplicated signals.
type Collector struct {
	Service *Service
	Source  SnapshotSource
	NodeID  string
	Logger  *slog.Logger
	Now     func() time.Time
	// StaleDeployment and StaleGap bound how long a condition may persist
	// before it escalates from WARNING to CRITICAL.
	StaleDeployment time.Duration
	StaleGap        time.Duration
}

// NewCollector returns a collector.
func NewCollector(service *Service, source SnapshotSource, nodeID string, logger *slog.Logger) (*Collector, error) {
	if service == nil || source == nil || nodeID == "" {
		return nil, fmt.Errorf("monitoring: collector requires service, source and node id")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Collector{Service: service, Source: source, NodeID: nodeID, Logger: logger,
		Now: time.Now, StaleDeployment: 10 * time.Minute, StaleGap: time.Hour}, nil
}

// CollectOnce observes the node and reconciles each event scope. A snapshot
// failure opens a monitor-source event and deliberately leaves existing core,
// worker, deployment and gap events untouched: an observation failure is not
// proof of recovery.
func (c *Collector) CollectOnce(ctx context.Context) error {
	snapshot, err := c.Source.Snapshot(ctx, c.NodeID)
	if err != nil {
		return c.Service.Reconcile(ctx, "MONITOR", c.NodeID, []Signal{{
			Fingerprint: "monitor:" + c.NodeID + ":snapshot", Kind: "MONITOR",
			Severity: SeverityCritical, Title: "Runtime snapshot could not be collected",
			NodeID: c.NodeID, ResourceType: "node", ResourceID: c.NodeID,
			Details: map[string]any{"reason": "snapshot_unavailable"},
		}})
	}
	if err := c.Service.Reconcile(ctx, "MONITOR", c.NodeID, nil); err != nil {
		c.Logger.Warn("monitor source event resolution failed")
	}
	now := c.Now()
	coreSignals := []Signal{}
	if !snapshot.CoreObserved {
		coreSignals = append(coreSignals, Signal{
			Fingerprint: "core:" + c.NodeID + ":process", Kind: "CORE",
			Severity: SeverityCritical, Title: "Core process state is not observable",
			NodeID: c.NodeID, ResourceType: "node", ResourceID: c.NodeID,
			Details: map[string]any{"reason": "process_status_unavailable"},
		})
	} else if !snapshot.CoreRunning {
		coreSignals = append(coreSignals, Signal{
			Fingerprint: "core:" + c.NodeID + ":process", Kind: "CORE",
			Severity: SeverityCritical, Title: "Core process is not running",
			NodeID: c.NodeID, ResourceType: "node", ResourceID: c.NodeID,
			Details: map[string]any{"reason": "process_not_running"},
		})
	}
	if snapshot.CoreObserved && snapshot.CoreRunning && !snapshot.ReadinessReady {
		reason := snapshot.ReadinessReason
		if len(reason) > 200 {
			reason = reason[:200]
		}
		coreSignals = append(coreSignals, Signal{
			Fingerprint: "core:" + c.NodeID + ":readiness", Kind: "CORE",
			Severity: SeverityWarning, Title: "Core readiness is not satisfied",
			NodeID: c.NodeID, ResourceType: "node", ResourceID: c.NodeID,
			Details: map[string]any{"reason": reason},
		})
	} else if snapshot.CoreObserved && snapshot.CoreRunning {
		// Healthy core: no signal; Reconcile resolves stale CORE events.
	}
	if err := c.Service.Reconcile(ctx, "CORE", c.NodeID, coreSignals); err != nil {
		return err
	}

	workerSignals := []Signal{}
	for _, worker := range snapshot.Workers {
		if worker.Running && worker.Healthy {
			continue
		}
		severity := SeverityWarning
		title := "Worker is unhealthy"
		if !worker.Running {
			severity = SeverityCritical
			title = "Worker is not running"
		}
		workerSignals = append(workerSignals, Signal{
			Fingerprint: "worker:" + c.NodeID + ":" + worker.Name, Kind: "WORKER",
			Severity: severity, Title: title,
			NodeID: c.NodeID, ResourceType: "worker", ResourceID: worker.Name,
			Details: map[string]any{"worker": worker.Name, "running": worker.Running},
		})
	}
	if err := c.Service.Reconcile(ctx, "WORKER", c.NodeID, workerSignals); err != nil {
		return err
	}

	deploymentSignals := []Signal{}
	for _, item := range snapshot.Deployments {
		severity := SeverityWarning
		if item.State == string(deployment.StateDegraded) {
			severity = SeverityCritical
		} else if now.UnixMilli()-item.StartedAtMs >= c.StaleDeployment.Milliseconds() {
			severity = SeverityCritical
		}
		deploymentSignals = append(deploymentSignals, Signal{
			Fingerprint: "deployment:" + c.NodeID + ":" + item.ID, Kind: "DEPLOYMENT",
			Severity: severity, Title: "Deployment requires attention",
			NodeID: c.NodeID, ResourceType: "deployment", ResourceID: item.ID,
			Details: map[string]any{"state": item.State, "age_ms": now.UnixMilli() - item.StartedAtMs},
		})
	}
	if err := c.Service.Reconcile(ctx, "DEPLOYMENT", c.NodeID, deploymentSignals); err != nil {
		return err
	}

	gapSignals := []Signal{}
	for _, gap := range snapshot.Gaps {
		severity := SeverityWarning
		if now.UnixMilli()-gap.StartedAtMs >= c.StaleGap.Milliseconds() {
			severity = SeverityCritical
		}
		details := map[string]any{"reason": gap.Reason}
		if gap.RuntimeKey != "" {
			details["runtime_key"] = gap.RuntimeKey
		}
		gapSignals = append(gapSignals, Signal{
			Fingerprint: "traffic-gap:" + gap.ID, Kind: "TRAFFIC_GAP",
			Severity: severity, Title: "Traffic accounting gap is open",
			NodeID: c.NodeID, ResourceType: "traffic_gap", ResourceID: gap.ID,
			Details: details,
		})
	}
	return c.Service.Reconcile(ctx, "TRAFFIC_GAP", c.NodeID, gapSignals)
}

// RuntimeSource is the production snapshot source.
type RuntimeSource struct {
	Process   core.ProcessController
	Readiness interface {
		Ready(ctx context.Context) (bool, string)
	}
	Workers     func() []WorkerHealth
	Deployments *deployment.Repository
	Traffic     *traffic.Repository
}

// Snapshot implements SnapshotSource.
func (s *RuntimeSource) Snapshot(ctx context.Context, nodeID string) (Snapshot, error) {
	var snapshot Snapshot
	if s.Process == nil {
		return snapshot, fmt.Errorf("monitoring: process controller is unavailable")
	}
	status, err := s.Process.Status(ctx)
	if err != nil {
		// The process layer is unobservable; report it as such rather than
		// claiming the core is down or alive.
		snapshot.CoreObserved = false
	} else {
		snapshot.CoreObserved = true
		snapshot.CoreRunning = status.Running && status.PID > 0
	}
	if s.Readiness != nil {
		snapshot.ReadinessReady, snapshot.ReadinessReason = s.Readiness.Ready(ctx)
	}
	if s.Workers != nil {
		snapshot.Workers = s.Workers()
	}
	if s.Deployments != nil {
		items, err := s.Deployments.ListDeployments(ctx, nodeID, 50)
		if err != nil {
			return snapshot, err
		}
		for _, item := range items {
			if item.State != deployment.StateValidating && item.State != deployment.StateReady &&
				item.State != deployment.StateApplying && item.State != deployment.StateVerifying &&
				item.State != deployment.StateRollingBack && item.State != deployment.StateDegraded {
				continue
			}
			snapshot.Deployments = append(snapshot.Deployments, DeploymentHealth{
				ID: item.ID, State: string(item.State), StartedAtMs: item.StartedAtMs,
			})
		}
	}
	if s.Traffic != nil {
		gaps, err := s.Traffic.ListGaps(ctx, nodeID, 100)
		if err != nil {
			return snapshot, err
		}
		for _, gap := range gaps {
			if gap.EndedAtMs != nil {
				continue
			}
			runtimeKey := ""
			if gap.RuntimeKey != nil {
				runtimeKey = *gap.RuntimeKey
			}
			snapshot.Gaps = append(snapshot.Gaps, GapHealth{
				ID: gap.ID, Reason: gap.Reason, RuntimeKey: runtimeKey, StartedAtMs: gap.StartedAtMs,
			})
		}
	}
	return snapshot, nil
}
