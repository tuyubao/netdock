package process

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/database"
)

func discardLogger() *slog.Logger { return slog.New(discardHandler{}) }

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

func newProcessTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	return db
}

func insertProcessNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'ACTIVE', 0, 0)`, id, id); err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

func TestControllerRejectsAnyUnitOtherThanXray(t *testing.T) {
	for _, unit := range []string{"ssh.service", "xray", "xray.service.bak", "other.service"} {
		if _, err := NewSystemdController(ControllerConfig{Unit: unit, Runner: &fakeRunner{}}); !errors.Is(err, core.ErrInvalidArgument) {
			t.Fatalf("NewSystemdController(%q) error = %v, want %v", unit, err, core.ErrInvalidArgument)
		}
	}
}

func TestStatusParsesTheFixedUnitProperties(t *testing.T) {
	runner := &fakeRunner{out: []byte("ActiveState=active\nMainPID=4242\n")}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	status, err := controller.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Running || status.PID != 4242 {
		t.Fatalf("status = %+v, want running PID 4242", status)
	}
	wantArgs := []string{"show", "xray.service", "--property=ActiveState,MainPID", "--no-pager"}
	if runner.name != "systemctl" || len(runner.args) != len(wantArgs) {
		t.Fatalf("ran %q %v, want systemctl %v", runner.name, runner.args, wantArgs)
	}
	for i := range wantArgs {
		if runner.args[i] != wantArgs[i] {
			t.Fatalf("argv = %v, want %v", runner.args, wantArgs)
		}
	}
}

func TestStatusInactiveIsNotRunning(t *testing.T) {
	runner := &fakeRunner{out: []byte("ActiveState=inactive\nMainPID=0\n")}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	status, err := controller.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Running {
		t.Fatalf("status = %+v, want not running", status)
	}
}

func TestStatusFailsClosedOnUnparsableOutput(t *testing.T) {
	runner := &fakeRunner{out: []byte("garbage\n")}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	if _, err := controller.Status(context.Background()); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Status error = %v, want %v", err, core.ErrUnavailable)
	}
}

func TestRestartUsesTheFixedArgv(t *testing.T) {
	runner := &fakeRunner{out: []byte("")}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	if err := controller.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if runner.name != "systemctl" || len(runner.args) != 2 || runner.args[0] != "restart" || runner.args[1] != "xray.service" {
		t.Fatalf("ran %q %v, want systemctl [restart xray.service]", runner.name, runner.args)
	}
}

// A restart whose job result never arrives is an unknown outcome: the
// caller must treat it as retryable, never as a definitive failure.
func TestRestartTimeoutIsAnUnknownOutcome(t *testing.T) {
	runner := &fakeRunner{block: true}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	err = controller.Restart(context.Background())
	if !errors.Is(err, core.ErrDeadlineExceeded) {
		t.Fatalf("Restart error = %v, want %v", err, core.ErrDeadlineExceeded)
	}
}

func TestRestartNonZeroExitIsUnavailable(t *testing.T) {
	runner := &fakeRunner{out: []byte("Job for xray.service failed"), err: errors.New("exit status 1")}
	controller, err := NewSystemdController(ControllerConfig{Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewSystemdController: %v", err)
	}
	if err := controller.Restart(context.Background()); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Restart error = %v, want %v", err, core.ErrUnavailable)
	}
}
