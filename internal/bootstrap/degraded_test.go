package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/user"
)

type fixedCheckpointRenderer struct{}

func (fixedCheckpointRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	content := []byte("{\"inbounds\":[]}\n")
	return core.RenderedConfig{Content: content, Digest: "fixed"}, nil
}

type acceptingCheckpointValidator struct{}

func (acceptingCheckpointValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	return core.ValidationReport{Valid: true, Validator: "test"}, nil
}

// TestStartupCheckpointDoesNotOverwriteDegradedRuntime covers the Final
// Acceptance Gate protection: a DEGRADED node has unknown runtime content,
// and startup must neither rewrite it nor claim the core is known.
func TestStartupCheckpointDoesNotOverwriteDegradedRuntime(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port, transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','node-1','trojan-tls','trojan',1,'127.0.0.1',8443,
		        '{"network":"tcp","security":"tls"}',
		        '{"enabled":true,"serverName":"example.com","certificateFile":"/tmp/cert.pem","keyFile":"/tmp/key.pem","alpn":["h2"]}',
		        0,0)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	users := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	coord := coordination.NewCoordinator(db)
	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	checkpoint, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: store, Renderer: fixedCheckpointRenderer{}, Validator: acceptingCheckpointValidator{},
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO config_revisions
		(id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms)
		VALUES ('rev-degraded','node-1',0,'RELEASE','ACTIVE','/tmp/degraded.json',?,0)`,
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatalf("insert revision: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO deployments
		(id, node_id, candidate_revision_id, fencing_token, state, started_at_ms, error_code)
		VALUES ('dep-degraded','node-1','rev-degraded',0,'DEGRADED',1,'ROLLBACK_HEALTH_FAILED')`); err != nil {
		t.Fatalf("insert deployment: %v", err)
	}
	runtimePath := store.CurrentRuntimePath()
	if err := os.MkdirAll(filepath.Dir(runtimePath), 0o700); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}
	const unknown = "unknown-runtime-content\n"
	if err := os.WriteFile(runtimePath, []byte(unknown), 0o600); err != nil {
		t.Fatalf("write runtime: %v", err)
	}

	app := &App{
		db: db, users: users, store: store, checkpoint: checkpoint, coord: coord,
		deployRepo: deployment.NewRepository(db), nodeID: "node-1",
	}
	err = app.checkpointStep(ctx)
	if !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("checkpointStep error = %v, want core.ErrDegraded", err)
	}
	content, err := os.ReadFile(runtimePath)
	if err != nil {
		t.Fatalf("read runtime: %v", err)
	}
	if string(content) != unknown {
		t.Fatalf("the startup checkpoint overwrote DEGRADED runtime content: %q", content)
	}

	// Once a newer deployment supersedes the DEGRADED one, the same step is
	// allowed and publishes the checkpoint again.
	if _, err := db.Exec(`INSERT INTO deployments
		(id, node_id, candidate_revision_id, fencing_token, state, started_at_ms)
		VALUES ('dep-newer','node-1','rev-degraded',0,'ACTIVE',2)`); err != nil {
		t.Fatalf("insert newer deployment: %v", err)
	}
	if err := app.checkpointStep(ctx); err != nil {
		t.Fatalf("checkpointStep after superseding: %v", err)
	}
	content, err = os.ReadFile(runtimePath)
	if err != nil {
		t.Fatalf("read runtime after checkpoint: %v", err)
	}
	if string(content) == unknown {
		t.Fatal("the checkpoint did not run after the DEGRADED deployment was superseded")
	}
}
