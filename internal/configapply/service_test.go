package configapply

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"netdock/internal/config"
	"netdock/internal/core"
	"netdock/internal/database"
)

type fakeEffective struct {
	preview           *config.PreparedDocument
	err               error
	accepted, applied bool
}

func (f *fakeEffective) Preview(context.Context, config.ApplyInput) (*config.PreparedDocument, error) {
	return f.preview, f.err
}
func (f *fakeEffective) Accept(context.Context, config.ApplyInput, *config.PreparedDocument) error {
	f.accepted = true
	return nil
}
func (f *fakeEffective) MarkApplied(context.Context, string, string) error {
	f.applied = true
	return nil
}

type fakeValidator struct {
	err   error
	calls int
}

func (f *fakeValidator) Validate(context.Context, string, []byte, []string) error {
	f.calls++
	return f.err
}

type fakeWriter struct {
	err    error
	writes int
}

func (f *fakeWriter) Write(context.Context, string, []byte) error { f.writes++; return f.err }

type fakeController struct {
	err      error
	restarts int
	status   func()
}

func (f *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true}, nil
}
func (f *fakeController) Restart(context.Context) error {
	f.restarts++
	if f.status != nil {
		f.status()
	}
	return f.err
}

type fakeHealth struct {
	err    error
	checks int
	status func()
}

func (f *fakeHealth) Check(context.Context, string, []byte) error {
	f.checks++
	if f.status != nil {
		f.status()
	}
	return f.err
}

func applyDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{Path: t.TempDir() + "/netdock.db"})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`INSERT INTO nodes(id,name,core_type,core_version_required,grpc_endpoint,desired_generation,observed_generation,status,created_at_ms,updated_at_ms) VALUES('node-1','node','xray','26.10.21','127.0.0.1:10085',0,0,'ACTIVE',1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func newApplyService(t *testing.T) (*Service, *fakeEffective, *fakeValidator, *fakeWriter, *fakeController, *fakeHealth) {
	t.Helper()
	effective := &fakeEffective{preview: &config.PreparedDocument{Effective: []byte(`{"inbounds":[]}`), Editable: []byte(`{"dns":{}}`), SHA256: "new-sha", Generation: 2}}
	validator, writer, controller, health := &fakeValidator{}, &fakeWriter{}, &fakeController{}, &fakeHealth{}
	service, err := NewService(ServiceConfig{DB: applyDB(t), Effective: effective, Validator: validator, Writer: writer, Controller: controller, Health: health})
	if err != nil {
		t.Fatal(err)
	}
	return service, effective, validator, writer, controller, health
}

func TestApplyStructuralConfigurationPersistsPhasesAndSucceeds(t *testing.T) {
	service, effective, _, writer, controller, health := newApplyService(t)
	ctx := context.Background()
	op, err := service.Apply(ctx, Request{NodeID: "node-1", Editable: []byte(`{"dns":{}}`), Source: "FULL_CONFIG"})
	if err != nil || op.State != StateValidating {
		t.Fatalf("Apply = %+v, %v", op, err)
	}
	controller.status = func() { assertState(t, service, op.ID, StateRestarting) }
	health.status = func() { assertState(t, service, op.ID, StateHealthChecking) }
	if err := service.Run(ctx, op.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := service.Get(ctx, op.ID)
	if err != nil || got.State != StateSucceeded {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if !effective.accepted || !effective.applied || writer.writes != 1 || controller.restarts != 1 || health.checks != 1 {
		t.Fatalf("effects accepted=%v applied=%v writes=%d restarts=%d health=%d", effective.accepted, effective.applied, writer.writes, controller.restarts, health.checks)
	}
}

func TestApplyValidationFailureLeavesRuntimeUntouched(t *testing.T) {
	service, effective, validator, writer, controller, _ := newApplyService(t)
	validator.err = errors.New("invalid candidate proxy-secret")
	op, err := service.Apply(context.Background(), Request{NodeID: "node-1", Editable: []byte(`{}`), Source: "FULL_CONFIG"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Run(context.Background(), op.ID); err == nil {
		t.Fatal("Run succeeded")
	}
	got, _ := service.Get(context.Background(), op.ID)
	if got.State != StateFailed || effective.accepted || writer.writes != 0 || controller.restarts != 0 {
		t.Fatalf("operation=%+v accepted=%v writes=%d restarts=%d", got, effective.accepted, writer.writes, controller.restarts)
	}
	if strings.Contains(got.ErrorMessage, "proxy-secret") || validator.calls != 1 {
		t.Fatalf("unsafe error=%q calls=%d", got.ErrorMessage, validator.calls)
	}
}

func TestApplyRestartFailureDoesNotRollbackAcceptedDesiredState(t *testing.T) {
	service, effective, _, writer, controller, health := newApplyService(t)
	controller.err = errors.New("restart failed")
	op, _ := service.Apply(context.Background(), Request{NodeID: "node-1", Editable: []byte(`{}`), Source: "INBOUND"})
	if err := service.Run(context.Background(), op.ID); err == nil {
		t.Fatal("Run succeeded")
	}
	got, _ := service.Get(context.Background(), op.ID)
	if got.State != StateFailed || !effective.accepted || effective.applied || writer.writes != 1 || controller.restarts != 1 || health.checks != 0 {
		t.Fatalf("operation=%+v accepted=%v applied=%v effects=%d/%d/%d", got, effective.accepted, effective.applied, writer.writes, controller.restarts, health.checks)
	}
}

func TestApplyRejectsASecondActiveOperationAndStalePreconditions(t *testing.T) {
	service, effective, _, _, _, _ := newApplyService(t)
	first, err := service.Apply(context.Background(), Request{NodeID: "node-1", Editable: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Apply(context.Background(), Request{NodeID: "node-1", Editable: []byte(`{}`)}); !errors.Is(err, ErrApplyInProgress) {
		t.Fatalf("second Apply error=%v", err)
	}
	if err := service.Run(context.Background(), first.ID); err != nil {
		t.Fatal(err)
	}
	effective.err = config.ErrEffectiveConflict
	if _, err := service.Apply(context.Background(), Request{NodeID: "node-1", Editable: []byte(`{}`), ExpectedDesiredSHA256: "old", ExpectedAppliedSHA256: "older"}); !errors.Is(err, config.ErrEffectiveConflict) {
		t.Fatalf("stale Apply error=%v", err)
	}
}

func assertState(t *testing.T, service *Service, id string, want State) {
	t.Helper()
	got, err := service.Get(context.Background(), id)
	if err != nil || got.State != want {
		t.Fatalf("state=%+v err=%v want=%s", got, err, want)
	}
}
