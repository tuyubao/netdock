package config

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
)

// discardHandler drops every record; the tests that do not assert on logs
// use it.
type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

// callLog records fake calls in the order they happen. It is safe for
// concurrent use so the concurrency tests can share one log.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

// recordingRenderer and recordingValidator share one call log so the tests
// can assert the exact checkpoint order: render, prepare, validate, activate.
type recordingRenderer struct {
	log      *callLog
	rendered core.RenderedConfig
	err      error
}

func (r *recordingRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	r.log.add("render")
	if r.err != nil {
		return core.RenderedConfig{}, r.err
	}
	return r.rendered, nil
}

type recordingValidator struct {
	log        *callLog
	report     core.ValidationReport
	err        error
	mu         sync.Mutex
	gotPath    string
	gotSecrets []string
}

func (v *recordingValidator) Validate(_ context.Context, candidatePath string, secrets []string) (core.ValidationReport, error) {
	v.log.add("validate")
	v.mu.Lock()
	v.gotPath = candidatePath
	v.gotSecrets = append([]string(nil), secrets...)
	v.mu.Unlock()
	if v.err != nil {
		return core.ValidationReport{}, v.err
	}
	return v.report, nil
}

func (v *recordingValidator) path() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.gotPath
}

func (v *recordingValidator) secrets() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.gotSecrets...)
}

func testSnapshot() DesiredSnapshot {
	return DesiredSnapshot{
		NodeID:     "node-1",
		Generation: 0,
		Config: core.DesiredConfig{
			Inbounds: []core.DesiredInbound{
				{
					Tag:           "trojan-tls",
					Protocol:      core.ProtocolTrojan,
					ListenAddress: "0.0.0.0",
					Port:          8443,
					Enabled:       true,
					TLS: core.TLSConfig{
						Enabled:         true,
						CertificatePath: "/etc/netdock/tls/cert.pem",
						KeyPath:         "/etc/netdock/tls/key.pem",
					},
					Users: []core.DesiredUser{
						{
							RuntimeKey: "nd:user-1",
							Enabled:    true,
							Credential: core.CredentialMaterial{
								Protocol: core.ProtocolTrojan,
								Secret:   "checkpoint-secret-1",
							},
						},
					},
				},
			},
		},
	}
}

func newCheckpointer(t *testing.T, db *sql.DB, renderer Renderer, validator Validator, logger *slog.Logger) *Checkpointer {
	t.Helper()
	checkpointer, err := NewCheckpointer(CheckpointerConfig{
		Store:     newStore(t, db),
		Renderer:  renderer,
		Validator: validator,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}
	return checkpointer
}

func TestCheckpointRendersValidatesThenActivates(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{
		log:      calls,
		rendered: core.RenderedConfig{Revision: "rev-1", Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"},
	}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	revision, err := checkpointer.Checkpoint(context.Background(), lease, testSnapshot())
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if revision.Kind != KindRecovery || revision.State != StateActive {
		t.Fatalf("revision = %+v, want an ACTIVE RECOVERY revision", revision)
	}
	entries := calls.snapshot()
	if len(entries) != 2 || entries[0] != "render" || entries[1] != "validate" {
		t.Fatalf("call order = %v, want [render validate] with activation implied", entries)
	}
	if validator.path() == "" {
		t.Fatal("the validator did not receive the candidate path")
	}
}

func TestCheckpointStopsWhenTheValidationFails(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{
		log:      calls,
		rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"},
	}
	validator := &recordingValidator{
		log:    calls,
		report: core.ValidationReport{Valid: false, Errors: []string{"bad configuration"}},
	}
	store := newStore(t, db)
	checkpointer, err := NewCheckpointer(CheckpointerConfig{
		Store: store, Renderer: renderer, Validator: validator, Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}

	_, err = checkpointer.Checkpoint(context.Background(), lease, testSnapshot())
	if !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("Checkpoint error = %v, want %v", err, ErrValidationFailed)
	}
	if !strings.Contains(err.Error(), "bad configuration") {
		t.Fatalf("error %q does not carry the validation detail", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d revisions were persisted for an invalid candidate", count)
	}

	entries, err := os.ReadDir(filepath.Join(store.dir, "node-1"))
	if err != nil {
		t.Fatalf("read node directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("the rejected candidate left the temp file %q behind", entry.Name())
		}
	}
}

func TestCheckpointStopsWhenRenderingFails(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{log: calls, err: core.NewError(core.ErrInvalidArgument, "xray.Render", "bad desired")}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	if _, err := checkpointer.Checkpoint(context.Background(), lease, testSnapshot()); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("Checkpoint error = %v, want %v", err, core.ErrInvalidArgument)
	}
	if entries := calls.snapshot(); len(entries) != 1 || entries[0] != "render" {
		t.Fatalf("calls = %v, want only render", entries)
	}
}

func TestCheckpointPassesEverySecretToTheValidator(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	snapshot := testSnapshot()
	snapshot.Config.Inbounds[0].Users = append(snapshot.Config.Inbounds[0].Users,
		core.DesiredUser{
			RuntimeKey: "nd:user-2",
			Enabled:    true,
			Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "checkpoint-secret-2"},
		})

	calls := &callLog{}
	renderer := &recordingRenderer{log: calls, rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	if _, err := checkpointer.Checkpoint(context.Background(), lease, snapshot); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	secrets := validator.secrets()
	joined := strings.Join(secrets, ",")
	if !strings.Contains(joined, "checkpoint-secret-1") || !strings.Contains(joined, "checkpoint-secret-2") {
		t.Fatalf("validator secrets = %v, want both user secrets", secrets)
	}
}

func TestCheckpointFailsWithAStaleLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	stale := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{log: calls, rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	if _, err := db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id = 'node-1'`); err != nil {
		t.Fatalf("backdate lease: %v", err)
	}
	coord := coordination.NewCoordinator(db)
	if _, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerCheckpoint, "cp-2", time.Minute); err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}

	_, err := checkpointer.Checkpoint(context.Background(), stale, testSnapshot())
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("Checkpoint error = %v, want %v", err, coordination.ErrLeaseLost)
	}
}

func TestCheckpointFailsWhenTheGenerationChanged(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{log: calls, rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	snapshot := testSnapshot()
	if _, err := db.Exec(`UPDATE nodes SET desired_generation = 1 WHERE id = 'node-1'`); err != nil {
		t.Fatalf("bump generation: %v", err)
	}

	_, err := checkpointer.Checkpoint(context.Background(), lease, snapshot)
	if !errors.Is(err, coordination.ErrGenerationChanged) {
		t.Fatalf("Checkpoint error = %v, want %v", err, coordination.ErrGenerationChanged)
	}
}

func TestCheckpointIsIdempotent(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	renderer := xray.NewRenderer()
	validator := &recordingValidator{report: core.ValidationReport{Valid: true}, log: &callLog{}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	first, err := checkpointer.Checkpoint(context.Background(), lease, testSnapshot())
	if err != nil {
		t.Fatalf("first Checkpoint: %v", err)
	}
	second, err := checkpointer.Checkpoint(context.Background(), lease, testSnapshot())
	if err != nil {
		t.Fatalf("second Checkpoint: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("idempotent checkpoints produced revisions %q and %q", first.ID, second.ID)
	}
}

func TestCheckpointRejectsMismatchedArguments(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	renderer := xray.NewRenderer()
	validator := &recordingValidator{report: core.ValidationReport{Valid: true}, log: &callLog{}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	if _, err := checkpointer.Checkpoint(context.Background(), nil, testSnapshot()); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("nil lease error = %v, want %v", err, core.ErrInvalidArgument)
	}

	mismatched := testSnapshot()
	mismatched.NodeID = "node-2"
	if _, err := checkpointer.Checkpoint(context.Background(), lease, mismatched); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("node mismatch error = %v, want %v", err, core.ErrInvalidArgument)
	}

	negative := testSnapshot()
	negative.Generation = -1
	if _, err := checkpointer.Checkpoint(context.Background(), lease, negative); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("negative generation error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

// A checkpoint log must describe the operation without ever carrying a
// credential.
type captureHandler struct {
	mu      sync.Mutex
	entries []string
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, record slog.Record) error {
	var b strings.Builder
	b.WriteString(record.Message)
	record.Attrs(func(attr slog.Attr) bool {
		b.WriteString(" ")
		b.WriteString(attr.Key)
		b.WriteString("=")
		b.WriteString(attr.Value.String())
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, b.String())
	h.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func TestCheckpointNeverLogsCredentials(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	lease := newLease(t, db, "node-1")

	handler := &captureHandler{}
	logger := slog.New(handler)
	renderer := xray.NewRenderer()
	validator := &recordingValidator{report: core.ValidationReport{Valid: true}, log: &callLog{}}
	checkpointer := newCheckpointer(t, db, renderer, validator, logger)

	if _, err := checkpointer.Checkpoint(context.Background(), lease, testSnapshot()); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	if len(handler.entries) == 0 {
		t.Fatal("the checkpoint logged nothing; the assertion would be vacuous")
	}
	for _, entry := range handler.entries {
		if strings.Contains(entry, "checkpoint-secret-1") {
			t.Fatalf("the log entry %q leaks the credential", entry)
		}
	}
}

func TestConcurrentCheckpointsAfterTakeoverOnlyTheNewLeaseSucceeds(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	stale := newLease(t, db, "node-1")

	calls := &callLog{}
	renderer := &recordingRenderer{log: calls, rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}}
	validator := &recordingValidator{log: calls, report: core.ValidationReport{Valid: true}}
	checkpointer := newCheckpointer(t, db, renderer, validator, slog.New(discardHandler{}))

	if _, err := db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id = 'node-1'`); err != nil {
		t.Fatalf("backdate lease: %v", err)
	}
	coord := coordination.NewCoordinator(db)
	current, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerCheckpoint, "cp-2", time.Minute)
	if err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}

	type result struct {
		revision *Revision
		err      error
	}
	staleResult := make(chan result, 1)
	currentResult := make(chan result, 1)
	go func() {
		revision, err := checkpointer.Checkpoint(context.Background(), stale, testSnapshot())
		staleResult <- result{revision, err}
	}()
	go func() {
		revision, err := checkpointer.Checkpoint(context.Background(), current, testSnapshot())
		currentResult <- result{revision, err}
	}()

	gotStale, gotCurrent := <-staleResult, <-currentResult
	if !errors.Is(gotStale.err, coordination.ErrLeaseLost) {
		t.Fatalf("stale checkpoint error = %v, want %v", gotStale.err, coordination.ErrLeaseLost)
	}
	if gotCurrent.err != nil {
		t.Fatalf("current checkpoint error = %v", gotCurrent.err)
	}
	if gotCurrent.revision == nil || gotCurrent.revision.State != StateActive {
		t.Fatalf("current revision = %+v, want an ACTIVE revision", gotCurrent.revision)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 1 {
		t.Fatalf("%d revisions were persisted, want exactly 1", count)
	}
}
