// Package health implements the layered health checks of
// ARCHITECTURE_DESIGN.md section 8.3.
//
// A single probe never proves health. The checker records one independent
// result per layer — process, version, gRPC API, StatsService, listener
// ownership, protocol canary, and authoritative runtime reconciliation —
// and the service is healthy only when every layer passed. Version
// observation is fail-closed: an unobservable or mismatched version keeps
// the service unhealthy.
package health

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"netdock/internal/core"
)

// DefaultAllowedCoreVersion is the only Xray version NetDock serves unless
// the caller configures an explicit allow list.
const DefaultAllowedCoreVersion = "26.10.21"

// VersionProbe observes the version of the running core.
type VersionProbe interface {
	CoreVersion(ctx context.Context) (string, error)
}

// Listener is one listening socket as observed by the listener inspector.
type Listener struct {
	// Address is the bound address, for example "0.0.0.0" or "127.0.0.1".
	Address string
	// Port is the bound port.
	Port uint32
	// OwnerPID is the process that owns the socket, or zero when the owner
	// could not be verified.
	OwnerPID int
	// OwnerUID is the kernel-reported socket UID. It is used only when the
	// caller explicitly allows the dedicated-service-UID fallback and procfs
	// prevents resolving another user's file descriptors.
	OwnerUID uint32
	// Listening reports whether the socket is in the LISTEN state.
	Listening bool

	// socketInode is the /proc socket inode; ownership resolution uses it.
	socketInode string
}

// ListenerInspector lists the listening sockets of the host.
type ListenerInspector interface {
	List(ctx context.Context) ([]Listener, error)
}

// ProcessUIDInspector resolves the effective UID of the observed core PID.
// ProcListenerInspector implements it without requiring ptrace access.
type ProcessUIDInspector interface {
	ProcessUID(ctx context.Context, pid int) (uint32, error)
}

// ListenerExpectation is one listener the deployment expects to exist.
type ListenerExpectation struct {
	// Address is the expected bound address.
	Address string
	// Port is the expected port.
	Port uint32
}

// Canary performs a protocol level check against the expected listeners.
type Canary interface {
	Check(ctx context.Context, expectations []ListenerExpectation) error
}

// InboundExpectation describes the runtime state of one inbound.
type InboundExpectation struct {
	// Tag is the inbound tag.
	Tag string
	// RuntimeKeys are the runtime keys the inbound must contain.
	RuntimeKeys []string
	// Listeners are the listeners the inbound must own.
	Listeners []ListenerExpectation
}

// DeploymentContext is the expected state a health check verifies.
type DeploymentContext struct {
	// PreviousPID is the PID observed before a controlled restart. When
	// set, the current PID must differ.
	PreviousPID int
	// Inbounds lists the expected runtime state per inbound.
	Inbounds []InboundExpectation
	// ServerName is the TLS server name used by the protocol canary.
	ServerName string
}

// CheckResult is one layer result. It always carries the duration.
type CheckResult struct {
	// Name is the layer name.
	Name string
	// Passed reports whether the layer passed.
	Passed bool
	// Duration is the time the layer took.
	Duration time.Duration
	// Detail explains a failure without carrying a credential.
	Detail string
}

// HealthReport is the layered result of one health pass.
type HealthReport struct {
	// CheckedAt is the pass time.
	CheckedAt time.Time
	// Results preserves every layer result and its duration.
	Results []CheckResult
	// ProcessAlive is the systemd/process layer.
	ProcessAlive bool
	// VersionVerified is the fail-closed version layer.
	VersionVerified bool
	// APIAvailable is the gRPC reachability layer.
	APIAvailable bool
	// StatsAvailable is the StatsService layer.
	StatsAvailable bool
	// ListenersOwned is the listener ownership layer.
	ListenersOwned bool
	// CanaryPassed is the protocol canary layer.
	CanaryPassed bool
	// RuntimeComplete is the authoritative user reconciliation layer.
	RuntimeComplete bool
	// Healthy is true only when every layer passed.
	Healthy bool
}

// CheckerConfig configures a Checker. Every dependency is required: a
// missing layer would otherwise be silently skipped.
type CheckerConfig struct {
	Controller      core.ProcessController
	Version         VersionProbe
	AllowedVersions []string
	Users           core.RuntimeUserManager
	Stats           core.TrafficCounterReader
	Listeners       ListenerInspector
	Canary          Canary
	Logger          *slog.Logger
	// AllowUIDOwnershipFallback permits listener ownership to be proven by a
	// matching dedicated service UID when cross-UID /proc/<pid>/fd inspection
	// is denied. Exact PID ownership remains preferred and a known mismatched
	// PID is never accepted.
	AllowUIDOwnershipFallback bool
}

// Checker runs the layered health checks.
type Checker struct {
	controller                core.ProcessController
	version                   VersionProbe
	allowedVersions           []string
	users                     core.RuntimeUserManager
	stats                     core.TrafficCounterReader
	listeners                 ListenerInspector
	canary                    Canary
	logger                    *slog.Logger
	allowUIDOwnershipFallback bool

	mu sync.Mutex
}

// NewChecker returns a checker.
func NewChecker(cfg CheckerConfig) (*Checker, error) {
	switch {
	case cfg.Controller == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "process controller is required")
	case cfg.Version == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "version probe is required")
	case cfg.Users == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "runtime user manager is required")
	case cfg.Stats == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "traffic counter reader is required")
	case cfg.Listeners == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "listener inspector is required")
	case cfg.Canary == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "health.NewChecker", "protocol canary is required")
	}
	allowed := cfg.AllowedVersions
	if len(allowed) == 0 {
		allowed = []string{DefaultAllowedCoreVersion}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Checker{
		controller: cfg.Controller, version: cfg.Version, allowedVersions: allowed,
		users: cfg.Users, stats: cfg.Stats, listeners: cfg.Listeners, canary: cfg.Canary,
		logger: logger, allowUIDOwnershipFallback: cfg.AllowUIDOwnershipFallback,
	}, nil
}

// Check runs every layer in order and preserves each result.
func (c *Checker) Check(ctx context.Context, dc DeploymentContext) HealthReport {
	c.mu.Lock()
	defer c.mu.Unlock()

	report := HealthReport{CheckedAt: time.Now()}
	run := func(name string, fn func() (bool, string)) bool {
		start := time.Now()
		passed, detail := fn()
		report.Results = append(report.Results, CheckResult{
			Name: name, Passed: passed, Duration: time.Since(start), Detail: detail,
		})
		if !passed {
			c.logger.Warn("health layer failed", slog.String("layer", name), slog.String("detail", detail))
		}
		return passed
	}

	var pid int
	report.ProcessAlive = run("process", func() (bool, string) {
		status, err := c.controller.Status(ctx)
		if err != nil {
			return false, "the process status could not be read: " + err.Error()
		}
		pid = status.PID
		if !status.Running || status.PID <= 0 {
			return false, "the core process is not running"
		}
		if dc.PreviousPID > 0 && status.PID == dc.PreviousPID {
			return false, "the core process was not restarted"
		}
		return true, ""
	})

	report.VersionVerified = run("version", func() (bool, string) {
		observed, err := c.version.CoreVersion(ctx)
		if err != nil {
			return false, "the core version could not be observed: " + err.Error()
		}
		for _, allowed := range c.allowedVersions {
			if observed == allowed {
				return true, ""
			}
		}
		return false, "the core reports an unallowed version"
	})

	observedUsers := map[string][]core.RuntimeUser{}
	var listErr error
	for _, inbound := range dc.Inbounds {
		users, err := c.users.ListRuntimeUsers(ctx, inbound.Tag)
		if err != nil {
			listErr = err
			break
		}
		observedUsers[inbound.Tag] = users
	}
	report.APIAvailable = run("api", func() (bool, string) {
		if listErr != nil {
			return false, "the gRPC runtime view could not be read: " + listErr.Error()
		}
		return true, ""
	})

	report.RuntimeComplete = run("runtime", func() (bool, string) {
		if listErr != nil {
			return false, "the runtime view is not authoritative"
		}
		for _, inbound := range dc.Inbounds {
			observed := map[string]bool{}
			for _, user := range observedUsers[inbound.Tag] {
				observed[user.RuntimeKey] = true
			}
			for _, expected := range inbound.RuntimeKeys {
				if !observed[expected] {
					return false, "inbound " + inbound.Tag + " is missing an expected runtime user"
				}
			}
			expectedSet := map[string]bool{}
			for _, expected := range inbound.RuntimeKeys {
				expectedSet[expected] = true
			}
			for key := range observed {
				if strings.HasPrefix(key, "nd:") && !expectedSet[key] {
					return false, "inbound " + inbound.Tag + " carries an unexpected managed runtime user"
				}
			}
		}
		return true, ""
	})

	report.StatsAvailable = run("stats", func() (bool, string) {
		if _, err := c.stats.ReadUserCounters(ctx); err != nil {
			return false, "the StatsService could not be read: " + err.Error()
		}
		return true, ""
	})

	var expectations []ListenerExpectation
	for _, inbound := range dc.Inbounds {
		expectations = append(expectations, inbound.Listeners...)
	}
	report.ListenersOwned = run("listeners", func() (bool, string) {
		listeners, err := c.listeners.List(ctx)
		if err != nil {
			return false, "the listeners could not be inspected: " + err.Error()
		}
		var processUID uint32
		uidKnown := false
		if c.allowUIDOwnershipFallback && pid > 0 {
			if resolver, ok := c.listeners.(ProcessUIDInspector); ok {
				if resolved, resolveErr := resolver.ProcessUID(ctx, pid); resolveErr == nil && resolved > 0 {
					processUID, uidKnown = resolved, true
				}
			}
		}
		for _, expected := range expectations {
			found := false
			for _, listener := range listeners {
				if !listener.Listening || listener.Port != expected.Port {
					continue
				}
				if expected.Address != "" && !sameAddress(expected.Address, listener.Address) {
					continue
				}
				exactPID := pid > 0 && listener.OwnerPID == pid
				dedicatedUID := listener.OwnerPID == 0 && uidKnown && listener.OwnerUID == processUID
				if !exactPID && !dedicatedUID {
					continue
				}
				found = true
				break
			}
			if !found {
				return false, "an expected listener is missing or owned by another process"
			}
		}
		return true, ""
	})

	report.CanaryPassed = run("canary", func() (bool, string) {
		if len(expectations) == 0 {
			return true, ""
		}
		if err := c.canary.Check(ctx, expectations); err != nil {
			return false, "the protocol canary failed: " + err.Error()
		}
		return true, ""
	})

	report.Healthy = report.ProcessAlive && report.VersionVerified && report.APIAvailable &&
		report.StatsAvailable && report.ListenersOwned && report.CanaryPassed && report.RuntimeComplete
	return report
}

// sameAddress compares a wildcard expectation with the observed address.
func sameAddress(expected, observed string) bool {
	if expected == observed {
		return true
	}
	return (expected == "0.0.0.0" || expected == "::") && observed != ""
}

// FailedLayers returns the names of the layers that did not pass.
func (r HealthReport) FailedLayers() []string {
	var failed []string
	for _, result := range r.Results {
		if !result.Passed {
			failed = append(failed, result.Name)
		}
	}
	return failed
}

var _ = errors.Is
