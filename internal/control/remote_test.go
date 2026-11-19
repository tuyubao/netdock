package control

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/deployment"
	"netdock/internal/inbound"
	"netdock/internal/secret"
	"netdock/internal/user"
)

func writeRemoteTLS(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "edge.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"edge.example.com"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, _ := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

type remoteFixture struct {
	control *controlFixture
	users   *user.Repository
	remote  *RemoteService
	worker  *ResultWorker
	nodeID  string
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	f := newControlFixture(t)
	tlsDir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeRemoteTLS(t, tlsDir)
	resolver, err := inbound.NewTLSResolver(tlsDir)
	if err != nil {
		t.Fatal(err)
	}
	inboundService, err := inbound.NewService(inbound.ServiceConfig{
		DB: f.db, Repo: inbound.NewRepository(f.db), Coordinator: coordination.NewCoordinator(f.db),
		Gate: deployment.NewRepository(f.db), TLS: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	createdInbound, err := inboundService.Create(context.Background(), inbound.CreateRequest{
		NodeID: f.nodeID, Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "127.0.0.1", Port: 18443, Enabled: true,
		TLS: inbound.TLSRef{ServerName: "edge.example.com", CertificateRef: "cert.pem", KeyRef: "key.pem", ALPN: []string{"h2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = createdInbound
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatal(err)
	}
	userRepo := user.NewRepository(f.db, cipher, user.HMACFingerprinter{MasterKey: key})
	userSvc, err := user.NewService(user.ServiceConfig{
		DB: f.db, Repo: userRepo, Coordinator: coordination.NewCoordinator(f.db),
		Gate: deployment.NewRepository(f.db),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := userSvc.Create(context.Background(), user.CreateRequest{
		NodeID: f.nodeID, InboundID: createdInbound.ID, DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "remote-secret", IdempotencyKey: "remote-user",
	}); err != nil {
		t.Fatal(err)
	}
	// Enroll the node so remote operations are accepted.
	_, plaintext, err := f.enroll.CreateToken(context.Background(), f.nodeID, "", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.enroll.Enroll(context.Background(), f.nodeID, plaintext, newAgentCSR(t, f.nodeID).csr); err != nil {
		t.Fatal(err)
	}
	commands := mustCommands(t, f)
	remote, err := NewRemoteService(RemoteConfig{
		DB: f.db, Nodes: f.nodes, Commands: commands, Users: userRepo,
		Renderer: xray.NewRenderer(), Coordinator: coordination.NewCoordinator(f.db),
		Dir: filepath.Join(t.TempDir(), "remote"), Now: func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewResultWorker(f.db, commands, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return &remoteFixture{control: f, users: userRepo, remote: remote, worker: worker, nodeID: f.nodeID}
}

func (f *remoteFixture) lastCommand(t *testing.T, commandType agentproto.CommandType) *Command {
	t.Helper()
	commands, err := mustCommands(t, f.control).List(context.Background(), f.nodeID, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range commands {
		if command.Type == commandType {
			return &command
		}
	}
	return nil
}

func TestRemoteDeployConvergesOnlyAfterHealthyObservation(t *testing.T) {
	f := newRemoteFixture(t)
	ctx := context.Background()
	deployment, err := f.remote.Deploy(ctx, f.nodeID, "", "")
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if deployment.DeploymentID == "" || deployment.CommandID == "" {
		t.Fatalf("deployment = %+v", deployment)
	}
	// The deployment is not ACTIVE before an Agent result.
	var state string
	if err := f.control.db.QueryRow(`SELECT state FROM deployments WHERE id=?`, deployment.DeploymentID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "APPLYING" {
		t.Fatalf("pre-result state = %s", state)
	}
	commands := mustCommands(t, f.control)
	command, err := commands.Find(ctx, deployment.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commands.Lease(ctx, f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	var payload agentproto.ApplyConfigPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ConfigSHA256 == "" || len(payload.Inbounds) == 0 {
		t.Fatalf("payload = %+v", payload)
	}
	if json.Valid(payload.Config) && containsAbsoluteTLS(payload.Config) {
		t.Fatal("the rendered template contains an absolute TLS path")
	}
	result := agentproto.ApplyConfigResult{
		Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
		ObservedActiveSHA256: payload.ConfigSHA256, Healthy: true,
		ObservedAtMs: f.control.now.UnixMilli(),
	}
	encoded, _ := json.Marshal(result)
	if _, err := commands.RecordResult(ctx, f.nodeID, agentproto.CommandResult{
		CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateSucceeded,
		Result: encoded, ResultSHA256: agentproto.Digest(encoded),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.control.db.QueryRow(`SELECT state FROM deployments WHERE id=?`, deployment.DeploymentID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "ACTIVE" {
		t.Fatalf("post-result state = %s", state)
	}
	var activeRevision string
	var observed int64
	if err := f.control.db.QueryRow(`SELECT COALESCE(active_revision_id,''), observed_generation FROM nodes WHERE id=?`,
		f.nodeID).Scan(&activeRevision, &observed); err != nil {
		t.Fatal(err)
	}
	if activeRevision == "" || observed != payload.Generation {
		t.Fatalf("node active=%q observed=%d generation=%d", activeRevision, observed, payload.Generation)
	}
	var revisionState, contentPath string
	if err := f.control.db.QueryRow(`SELECT state, content_path FROM config_revisions WHERE id=?`,
		activeRevision).Scan(&revisionState, &contentPath); err != nil {
		t.Fatal(err)
	}
	if revisionState != "ACTIVE" {
		t.Fatalf("revision state = %s", revisionState)
	}
	content, err := os.ReadFile(contentPath)
	if err != nil || !json.Valid(content) {
		t.Fatalf("revision content: %v", err)
	}
}

func TestRemoteEffectiveConfigApplyCarriesNoRollbackAndConvergesOperation(t *testing.T) {
	f := newRemoteFixture(t)
	ctx := context.Background()
	prepared := &config.PreparedDocument{Effective: []byte(`{"inbounds":[]}`), SHA256: agentproto.Digest([]byte(`{"inbounds":[]}`)), Generation: 7}
	if _, err := f.control.db.Exec(`INSERT INTO effective_configs(node_id,editable_ciphertext,editable_nonce,key_version,desired_sha256,applied_sha256,created_at_ms,updated_at_ms) VALUES(?,X'01',X'000000000000000000000000',1,?,'old',1,1)`, f.nodeID, prepared.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := f.control.db.Exec(`INSERT INTO config_apply_operations(id,node_id,state,source,candidate_sha256,generation,created_at_ms,updated_at_ms) VALUES('apply-remote',?,'VALIDATING','FULL_CONFIG',?,7,1,1)`, f.nodeID, prepared.SHA256); err != nil {
		t.Fatal(err)
	}
	command, err := f.remote.ApplyEffective(ctx, f.nodeID, "apply-remote", prepared, "old")
	if err != nil {
		t.Fatal(err)
	}
	var payload agentproto.ApplyConfigPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.NoRollback || payload.OperationID != "apply-remote" || payload.ProposedPlan != "RESTART" {
		t.Fatalf("payload=%+v", payload)
	}
	if payload.NodeAdvertisedHost != "edge.example.com" || len(payload.Inbounds) != 1 ||
		payload.Inbounds[0].Tag != "trojan-tls" || payload.Inbounds[0].ServerName != "edge.example.com" {
		t.Fatalf("health metadata missing from effective apply payload: %+v", payload)
	}
	commands := mustCommands(t, f.control)
	if _, err := commands.Lease(ctx, f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	result := agentproto.ApplyConfigResult{OperationID: "apply-remote", AppliedPlan: "RESTART", Phases: []string{"VALIDATING", "RESTARTING", "SUCCEEDED"}, Generation: 7, ConfigSHA256: prepared.SHA256, ObservedActiveSHA256: prepared.SHA256, Healthy: true}
	encoded, _ := json.Marshal(result)
	if _, err := commands.RecordResult(ctx, f.nodeID, agentproto.CommandResult{CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateSucceeded, Result: encoded, ResultSHA256: agentproto.Digest(encoded)}); err != nil {
		t.Fatal(err)
	}
	if err := f.worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var state, applied string
	if err := f.control.db.QueryRow(`SELECT state FROM config_apply_operations WHERE id='apply-remote'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if err := f.control.db.QueryRow(`SELECT applied_sha256 FROM effective_configs WHERE node_id=?`, f.nodeID).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if state != "SUCCEEDED" || applied != prepared.SHA256 {
		t.Fatalf("state=%s applied=%s", state, applied)
	}
}

func TestRemoteEffectiveConfigFailureTracksTheConfigurationLeftActive(t *testing.T) {
	f := newRemoteFixture(t)
	ctx := context.Background()
	content := []byte(`{"inbounds":[]}`)
	prepared := &config.PreparedDocument{Effective: content, SHA256: agentproto.Digest(content), Generation: 7}
	if _, err := f.control.db.Exec(`INSERT INTO effective_configs(node_id,editable_ciphertext,editable_nonce,key_version,desired_sha256,applied_sha256,created_at_ms,updated_at_ms) VALUES(?,X'01',X'000000000000000000000000',1,?,'old',1,1)`, f.nodeID, prepared.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := f.control.db.Exec(`INSERT INTO config_apply_operations(id,node_id,state,source,candidate_sha256,generation,created_at_ms,updated_at_ms) VALUES('apply-degraded',?,'VALIDATING','INBOUND',?,7,1,1)`, f.nodeID, prepared.SHA256); err != nil {
		t.Fatal(err)
	}
	command, err := f.remote.ApplyEffective(ctx, f.nodeID, "apply-degraded", prepared, "old")
	if err != nil {
		t.Fatal(err)
	}
	commands := mustCommands(t, f.control)
	if _, err := commands.Lease(ctx, f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	result := agentproto.ApplyConfigResult{OperationID: "apply-degraded", AppliedPlan: "RESTART", Generation: 7, ConfigSHA256: prepared.SHA256, ObservedActiveSHA256: prepared.SHA256, Healthy: false, Degraded: true}
	encoded, _ := json.Marshal(result)
	if _, err := commands.RecordResult(ctx, f.nodeID, agentproto.CommandResult{CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateFailed, Result: encoded, ResultSHA256: agentproto.Digest(encoded), ErrorCode: "HEALTH_CHECK_FAILED"}); err != nil {
		t.Fatal(err)
	}
	if err := f.worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var state, applied string
	if err := f.control.db.QueryRow(`SELECT state FROM config_apply_operations WHERE id='apply-degraded'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if err := f.control.db.QueryRow(`SELECT applied_sha256 FROM effective_configs WHERE node_id=?`, f.nodeID).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if state != "FAILED" || applied != prepared.SHA256 {
		t.Fatalf("state=%s applied=%s want failed operation with active digest %s", state, applied, prepared.SHA256)
	}
}

func TestRemoteReconcileMarksOperationsAndCredentials(t *testing.T) {
	f := newRemoteFixture(t)
	ctx := context.Background()
	// The pending ADD operation is picked up by the user sync worker.
	if err := f.remote.SyncUsersOnce(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	commands := mustCommands(t, f.control)
	list, err := commands.List(ctx, f.nodeID, "PENDING", 10)
	if err != nil || len(list) != 1 || list[0].Type != agentproto.CommandReconcileUsers {
		t.Fatalf("commands = %+v, %v", list, err)
	}
	command, err := commands.Find(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commands.Lease(ctx, f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	var payload agentproto.ReconcileUsersPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Users) != 1 || payload.ConfigSHA256 == "" {
		t.Fatalf("payload = %+v", payload)
	}
	result := agentproto.ReconcileUsersResult{
		Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256, Verified: true,
		ObservedUsers: []agentproto.ObservedUser{{
			InboundTag: payload.Users[0].InboundTag, RuntimeKey: payload.Users[0].RuntimeKey,
			Protocol: payload.Users[0].Protocol,
		}},
		ObservedAtMs: f.control.now.UnixMilli(),
	}
	encoded, _ := json.Marshal(result)
	if _, err := commands.RecordResult(ctx, f.nodeID, agentproto.CommandResult{
		CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateSucceeded,
		Result: encoded, ResultSHA256: agentproto.Digest(encoded),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var operationState, syncState string
	if err := f.control.db.QueryRow(`SELECT state FROM runtime_user_operations LIMIT 1`).Scan(&operationState); err != nil {
		t.Fatal(err)
	}
	if operationState != "SUCCEEDED" {
		t.Fatalf("operation state = %s", operationState)
	}
	if err := f.control.db.QueryRow(`SELECT sync_state FROM user_credentials LIMIT 1`).Scan(&syncState); err != nil {
		t.Fatal(err)
	}
	if syncState != "IN_SYNC" {
		t.Fatalf("credential sync state = %s", syncState)
	}
	var observed int64
	if err := f.control.db.QueryRow(`SELECT observed_generation FROM nodes WHERE id=?`, f.nodeID).Scan(&observed); err != nil {
		t.Fatal(err)
	}
	if observed != payload.Generation {
		t.Fatalf("observed generation = %d, want %d", observed, payload.Generation)
	}
}

func containsAbsoluteTLS(config []byte) bool {
	var document struct {
		Inbounds []struct {
			Stream struct {
				TLS struct {
					Certificates []struct {
						CertificateFile string `json:"certificateFile"`
						KeyFile         string `json:"keyFile"`
					} `json:"certificates"`
				} `json:"tlsSettings"`
			} `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(config, &document); err != nil {
		return false
	}
	for _, inbound := range document.Inbounds {
		for _, certificate := range inbound.Stream.TLS.Certificates {
			if filepath.IsAbs(certificate.CertificateFile) || filepath.IsAbs(certificate.KeyFile) {
				return true
			}
		}
	}
	return false
}

var _ = sql.ErrNoRows
