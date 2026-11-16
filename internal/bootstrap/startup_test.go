package bootstrap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func recordingSteps(order *[]string) StartupSteps {
	step := func(name string, err error) func(context.Context) error {
		return func(context.Context) error {
			*order = append(*order, name)
			return err
		}
	}
	return StartupSteps{
		Migrate:            step("migrate", nil),
		OpenStore:          step("open_store", nil),
		RecoverDeployments: step("recover_deployments", nil),
		ObserveCore:        step("observe_core", nil),
		Checkpoint:         step("checkpoint", nil),
		ReconcileUsers:     step("reconcile_users", nil),
		StartWorkers:       step("start_workers", nil),
		StartHTTP:          step("start_http", nil),
	}
}

func TestRunStartupUsesTheArchitectureOrder(t *testing.T) {
	var order []string
	state := NewStartupState()
	if err := RunStartup(context.Background(), recordingSteps(&order), state, discardLogger()); err != nil {
		t.Fatalf("RunStartup: %v", err)
	}
	want := []string{"migrate", "open_store", "recover_deployments", "observe_core",
		"checkpoint", "reconcile_users", "start_workers", "start_http"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("startup order = %v, want %v", order, want)
	}
	snapshot := state.Snapshot()
	if !snapshot.StartupComplete || !snapshot.CoreKnown {
		t.Fatalf("state = %+v, want complete with a known core", snapshot)
	}
}

// A core-dependent step must not stop the management API: the ordered
// attempt continues, readiness stays false, and HTTP is opened last.
func TestRunStartupToleratesCoreFailuresAndStillServesHTTP(t *testing.T) {
	var order []string
	steps := recordingSteps(&order)
	steps.ObserveCore = func(context.Context) error {
		order = append(order, "observe_core")
		return errors.New("xray is down")
	}
	state := NewStartupState()
	if err := RunStartup(context.Background(), steps, state, discardLogger()); err != nil {
		t.Fatalf("RunStartup: %v", err)
	}
	if !strings.Contains(strings.Join(order, ","), "start_http") {
		t.Fatalf("HTTP was not started after a core failure: %v", order)
	}
	snapshot := state.Snapshot()
	if !snapshot.StartupComplete {
		t.Fatal("startup did not complete after a core failure")
	}
	if snapshot.CoreKnown {
		t.Fatal("core is reported known although observation failed")
	}
}

func TestRunStartupAbortsOnARequiredFailure(t *testing.T) {
	var order []string
	steps := recordingSteps(&order)
	steps.Migrate = func(context.Context) error {
		order = append(order, "migrate")
		return errors.New("migration failed")
	}
	state := NewStartupState()
	if err := RunStartup(context.Background(), steps, state, discardLogger()); err == nil {
		t.Fatal("RunStartup succeeded despite a migration failure")
	}
	for _, name := range order {
		if name == "start_http" {
			t.Fatal("HTTP was opened after a required startup step failed")
		}
	}
	if state.Snapshot().StartupComplete {
		t.Fatal("startup is marked complete after a required failure")
	}
}

func TestRunStartupRequiresMandatorySteps(t *testing.T) {
	state := NewStartupState()
	if err := RunStartup(context.Background(), StartupSteps{}, state, discardLogger()); err == nil {
		t.Fatal("RunStartup accepted an empty step set")
	}
}

// A readiness gate must never claim ready before startup completes, while
// the database is unwritable, or while a worker is unhealthy.
func TestReadinessGateFailsClosed(t *testing.T) {
	state := NewStartupState()
	gate := &ReadinessGate{State: state, Ping: func(context.Context) error { return nil }}
	if ready, _ := gate.Ready(context.Background()); ready {
		t.Fatal("readiness is true before startup completes")
	}
	state.SetStartupComplete(true)
	state.SetCoreKnown(true)
	if ready, _ := gate.Ready(context.Background()); !ready {
		t.Fatal("readiness is false after a complete startup")
	}
	state.SetWorkersHealthy(false)
	if ready, _ := gate.Ready(context.Background()); ready {
		t.Fatal("readiness is true with an unhealthy worker")
	}
	state.SetWorkersHealthy(true)
	gate.Ping = func(context.Context) error { return errors.New("db locked") }
	if ready, _ := gate.Ready(context.Background()); ready {
		t.Fatal("readiness is true with an unwritable database")
	}
}

func TestControlReadinessDoesNotRequireALocalCore(t *testing.T) {
	state := NewStartupState()
	state.SetStartupComplete(true)
	state.SetWorkersHealthy(true)
	gate := &ReadinessGate{State: state, Ping: func(context.Context) error { return nil }, IgnoreCore: true}
	if ready, reason := gate.Ready(context.Background()); !ready {
		t.Fatalf("control readiness = false, reason=%q", reason)
	}
}
