package health

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"netdock/internal/core"
)

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

type fakeController struct {
	status core.ProcessStatus
	err    error
}

func (c *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	return c.status, c.err
}

func (c *fakeController) Restart(context.Context) error { return nil }

type fakeVersion struct {
	version string
	err     error
}

func (v *fakeVersion) CoreVersion(context.Context) (string, error) { return v.version, v.err }

type fakeUsers struct {
	byTag map[string][]core.RuntimeUser
	err   error
}

func (u *fakeUsers) ListRuntimeUsers(_ context.Context, tag string) ([]core.RuntimeUser, error) {
	if u.err != nil {
		return nil, u.err
	}
	return u.byTag[tag], nil
}

func (u *fakeUsers) AddRuntimeUser(context.Context, string, core.RuntimeUser) error { return nil }
func (u *fakeUsers) RemoveRuntimeUser(context.Context, string, string) error        { return nil }

type fakeStats struct{ err error }

func (s *fakeStats) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{}, s.err
}

type fakeListeners struct {
	listeners  []Listener
	err        error
	processUID uint32
	uidErr     error
}

func (l *fakeListeners) List(context.Context) ([]Listener, error) { return l.listeners, l.err }
func (l *fakeListeners) ProcessUID(context.Context, int) (uint32, error) {
	return l.processUID, l.uidErr
}

type fakeCanary struct{ err error }

func (c *fakeCanary) Check(context.Context, []ListenerExpectation) error { return c.err }

func healthyConfig() CheckerConfig {
	return CheckerConfig{
		Controller:      &fakeController{status: core.ProcessStatus{Running: true, PID: 4242}},
		Version:         &fakeVersion{version: "26.10.21"},
		AllowedVersions: []string{"26.10.21"},
		Users:           &fakeUsers{byTag: map[string][]core.RuntimeUser{"trojan-tls": {{RuntimeKey: "nd:a"}}}},
		Stats:           &fakeStats{},
		Listeners: &fakeListeners{listeners: []Listener{
			{Address: "0.0.0.0", Port: 8443, OwnerPID: 4242, Listening: true},
		}},
		Canary: &fakeCanary{},
		Logger: slog.New(discardHandler{}),
	}
}

func healthyContext() DeploymentContext {
	return DeploymentContext{
		Inbounds: []InboundExpectation{{
			Tag: "trojan-tls", RuntimeKeys: []string{"nd:a"},
			Listeners: []ListenerExpectation{{Address: "0.0.0.0", Port: 8443}},
		}},
	}
}

func TestHealthyReportSetsEveryDimension(t *testing.T) {
	checker, err := NewChecker(healthyConfig())
	if err != nil {
		t.Fatalf("NewChecker: %v", err)
	}
	report := checker.Check(context.Background(), healthyContext())
	if !report.Healthy {
		t.Fatalf("report = %+v, want healthy", report)
	}
	for name, value := range map[string]bool{
		"ProcessAlive":    report.ProcessAlive,
		"VersionVerified": report.VersionVerified,
		"APIAvailable":    report.APIAvailable,
		"StatsAvailable":  report.StatsAvailable,
		"ListenersOwned":  report.ListenersOwned,
		"CanaryPassed":    report.CanaryPassed,
		"RuntimeComplete": report.RuntimeComplete,
	} {
		if !value {
			t.Fatalf("dimension %s is false in a healthy report", name)
		}
	}
	if len(report.Results) < 6 {
		t.Fatalf("results = %+v, want every check preserved", report.Results)
	}
	seen := map[string]bool{}
	for _, result := range report.Results {
		seen[result.Name] = true
		if result.Duration < 0 {
			t.Fatalf("result %s has a negative duration", result.Name)
		}
	}
	for _, name := range []string{"process", "version", "api", "stats", "listeners", "canary", "runtime"} {
		if !seen[name] {
			t.Fatalf("result %q missing from the report", name)
		}
	}
}

func TestDedicatedProcessUIDCanProveListenerOwnershipWhenProcFDsAreUnreadable(t *testing.T) {
	cfg := healthyConfig()
	cfg.AllowUIDOwnershipFallback = true
	cfg.Listeners = &fakeListeners{
		processUID: 996,
		listeners:  []Listener{{Address: "0.0.0.0", Port: 8443, OwnerUID: 996, Listening: true}},
	}
	checker, err := NewChecker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	report := checker.Check(context.Background(), healthyContext())
	if !report.Healthy || !report.ListenersOwned {
		t.Fatalf("report = %+v, want dedicated UID ownership accepted", report)
	}
}

func TestDedicatedProcessUIDFallbackRejectsAnotherUID(t *testing.T) {
	cfg := healthyConfig()
	cfg.AllowUIDOwnershipFallback = true
	cfg.Listeners = &fakeListeners{
		processUID: 996,
		listeners:  []Listener{{Address: "0.0.0.0", Port: 8443, OwnerUID: 999, Listening: true}},
	}
	checker, err := NewChecker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.ListenersOwned {
		t.Fatalf("report = %+v, want a mismatched UID rejected", report)
	}
}

func TestProcessDownIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Controller = &fakeController{status: core.ProcessStatus{Running: false}}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.ProcessAlive {
		t.Fatalf("report = %+v, want an unhealthy process dimension", report)
	}
}

func TestProcessThatDidNotRestartIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Controller = &fakeController{status: core.ProcessStatus{Running: true, PID: 4242}}
	checker, _ := NewChecker(cfg)
	ctx := healthyContext()
	ctx.PreviousPID = 4242
	report := checker.Check(context.Background(), ctx)
	if report.Healthy || report.ProcessAlive {
		t.Fatalf("report = %+v, want the unchanged PID rejected", report)
	}
}

func TestVersionMismatchIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Version = &fakeVersion{version: "25.1.0"}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.VersionVerified {
		t.Fatalf("report = %+v, want the version mismatch rejected", report)
	}
}

func TestUnobservableVersionIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Version = &fakeVersion{err: errors.New("cannot run the binary")}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.VersionVerified {
		t.Fatalf("report = %+v, want the unobservable version rejected", report)
	}
}

func TestIncompleteRuntimeViewIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Users = &fakeUsers{err: core.NewError(core.ErrIncompleteRuntimeView, "List", "partial")}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.APIAvailable || report.RuntimeComplete {
		t.Fatalf("report = %+v, want the partial view rejected", report)
	}
}

func TestMissingRuntimeUserIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Users = &fakeUsers{byTag: map[string][]core.RuntimeUser{"trojan-tls": {}}}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.RuntimeComplete {
		t.Fatalf("report = %+v, want the missing user rejected", report)
	}
}

func TestStatsUnavailableIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Stats = &fakeStats{err: errors.New("stats down")}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.StatsAvailable {
		t.Fatalf("report = %+v, want stats unavailable", report)
	}
}

func TestListenerOwnedByAnotherProcessIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Listeners = &fakeListeners{listeners: []Listener{
		{Address: "0.0.0.0", Port: 8443, OwnerPID: 999, Listening: true},
	}}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.ListenersOwned {
		t.Fatalf("report = %+v, want the foreign listener rejected", report)
	}
}

func TestMissingListenerIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Listeners = &fakeListeners{}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.ListenersOwned {
		t.Fatalf("report = %+v, want the missing listener rejected", report)
	}
}

func TestCanaryFailureIsNotHealthy(t *testing.T) {
	cfg := healthyConfig()
	cfg.Canary = &fakeCanary{err: errors.New("handshake failed")}
	checker, _ := NewChecker(cfg)
	report := checker.Check(context.Background(), healthyContext())
	if report.Healthy || report.CanaryPassed {
		t.Fatalf("report = %+v, want the canary failure", report)
	}
}

func TestNewCheckerRejectsMissingDependencies(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*CheckerConfig)
	}{
		{"no controller", func(c *CheckerConfig) { c.Controller = nil }},
		{"no version", func(c *CheckerConfig) { c.Version = nil }},
		{"no users", func(c *CheckerConfig) { c.Users = nil }},
		{"no stats", func(c *CheckerConfig) { c.Stats = nil }},
		{"no listeners", func(c *CheckerConfig) { c.Listeners = nil }},
		{"no canary", func(c *CheckerConfig) { c.Canary = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := healthyConfig()
			tc.mutate(&cfg)
			if _, err := NewChecker(cfg); !errors.Is(err, core.ErrInvalidArgument) {
				t.Fatalf("NewChecker error = %v, want %v", err, core.ErrInvalidArgument)
			}
		})
	}
}

var _ = time.Now
