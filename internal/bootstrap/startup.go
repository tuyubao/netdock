package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// StartupState carries the readiness gates of the process. It is updated by
// the ordered startup and by the supervised workers; readiness is fail
// closed until every gate is satisfied.
type StartupState struct {
	mu              sync.RWMutex
	startupComplete bool
	coreKnown       bool
	workersHealthy  bool
}

// StartupSnapshot is a consistent view of the readiness gates.
type StartupSnapshot struct {
	StartupComplete bool
	CoreKnown       bool
	WorkersHealthy  bool
}

// NewStartupState returns a state that is not ready.
func NewStartupState() *StartupState {
	return &StartupState{workersHealthy: true}
}

// SetStartupComplete records that the ordered startup attempt finished.
func (s *StartupState) SetStartupComplete(complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startupComplete = complete
}

// SetCoreKnown records whether the core was observed at startup.
func (s *StartupState) SetCoreKnown(known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.coreKnown = known
}

// SetWorkersHealthy records whether all background workers are running
// stably. It is a liveness/stability signal only: a healthy worker loop may
// still have failed its latest business operation (for example a traffic
// sample rejected as stale, or a reconcile pass that found the lease busy).
// Those outcomes are reported through their own state (traffic gaps,
// deployment state, component readiness) and must not be collapsed into this
// flag.
func (s *StartupState) SetWorkersHealthy(healthy bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workersHealthy = healthy
}

// Snapshot returns a consistent view of the gates.
func (s *StartupState) Snapshot() StartupSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return StartupSnapshot{
		StartupComplete: s.startupComplete,
		CoreKnown:       s.coreKnown,
		WorkersHealthy:  s.workersHealthy,
	}
}

// ReadinessProvider is the readiness contract the API consumes.
type ReadinessProvider interface {
	Ready(ctx context.Context) (bool, string)
}

// ReadinessGate combines the startup gates, a database writability probe and
// an optional component readiness provider. It never reports ready before
// startup completes, while a worker is unhealthy, while the database is not
// writable, or while the core is unknown.
type ReadinessGate struct {
	State *StartupState
	Ping  func(ctx context.Context) error
	Base  ReadinessProvider
	// IgnoreCore is true for the Control process, which does not own a local
	// Xray runtime. Agent runtime readiness is reported per node instead.
	IgnoreCore bool
}

// Ready implements the API readiness provider.
func (g *ReadinessGate) Ready(ctx context.Context) (bool, string) {
	if g == nil || g.State == nil {
		return false, "readiness is not configured"
	}
	snapshot := g.State.Snapshot()
	if !snapshot.StartupComplete {
		return false, "startup recovery has not completed"
	}
	if !snapshot.WorkersHealthy {
		return false, "a background worker is unhealthy"
	}
	if g.Ping != nil {
		if err := g.Ping(ctx); err != nil {
			return false, "the database is not writable"
		}
	}
	if !g.IgnoreCore && !snapshot.CoreKnown {
		return false, "the core state is not known"
	}
	if g.Base != nil {
		return g.Base.Ready(ctx)
	}
	return true, ""
}

// StartupSteps is the ordered startup contract of ARCHITECTURE_DESIGN.md
// section 8. A nil core-dependent step means the component could not be
// composed; it is skipped and readiness stays false for the core.
type StartupSteps struct {
	Migrate            func(ctx context.Context) error
	OpenStore          func(ctx context.Context) error
	RecoverDeployments func(ctx context.Context) error
	ObserveCore        func(ctx context.Context) error
	Checkpoint         func(ctx context.Context) error
	ReconcileUsers     func(ctx context.Context) error
	StartWorkers       func(ctx context.Context) error
	StartHTTP          func(ctx context.Context) error
}

// RunStartup executes the steps in the architecture order.
//
// Migrations, the store/keyring, worker start, and the HTTP listener are
// required: a failure aborts before the management listener opens. The
// core-dependent steps are tolerated: their failures are logged, readiness
// stays false, and the later steps (workers, HTTP) still run so the
// authenticated read-only management surface remains available while Xray is
// down.
func RunStartup(ctx context.Context, steps StartupSteps, state *StartupState, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	type entry struct {
		name     string
		fn       func(context.Context) error
		required bool
	}
	entries := []entry{
		{"migrate", steps.Migrate, true},
		{"open_store", steps.OpenStore, true},
		{"recover_deployments", steps.RecoverDeployments, false},
		{"observe_core", steps.ObserveCore, false},
		{"checkpoint", steps.Checkpoint, false},
		{"reconcile_users", steps.ReconcileUsers, false},
		{"start_workers", steps.StartWorkers, true},
		{"start_http", steps.StartHTTP, true},
	}
	coreFailed := false
	for _, item := range entries {
		if item.fn == nil {
			if item.required {
				return fmt.Errorf("bootstrap: startup step %s is required", item.name)
			}
			logger.Warn("startup step skipped: component unavailable", slog.String("step", item.name))
			coreFailed = true
			continue
		}
		if err := safeCall(ctx, item.fn); err != nil {
			if item.required {
				state.SetStartupComplete(false)
				return fmt.Errorf("bootstrap: startup step %s failed: %w", item.name, err)
			}
			coreFailed = true
			logger.Warn("core-dependent startup step failed; management stays available",
				slog.String("step", item.name), slog.String("error", err.Error()))
		}
	}
	state.SetCoreKnown(!coreFailed)
	state.SetStartupComplete(true)
	return nil
}

// safeCall runs a startup step and turns a panic into an error.
func safeCall(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	return fn(ctx)
}

var errNotConfigured = errors.New("not configured")
