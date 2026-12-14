package control

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"netdock/internal/agent"
	"netdock/internal/agentproto"
	"netdock/internal/audit"
	"netdock/internal/secret"
)

func writeTestServerCertificate(t *testing.T, dir string) (certFile, keyFile, caFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "control.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certFile = filepath.Join(dir, "server.crt")
	keyFile = filepath.Join(dir, "server.key")
	caFile = filepath.Join(dir, "control-ca.pem")
	for path, content := range map[string][]byte{certFile: certPEM, keyFile: keyPEM, caFile: certPEM} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile, caFile
}

type runnerExecutor struct {
	mu    sync.Mutex
	calls map[agentproto.CommandType]int
}

func (e *runnerExecutor) Execute(_ context.Context, command agentproto.Command) agentproto.CommandResult {
	e.mu.Lock()
	if e.calls == nil {
		e.calls = map[agentproto.CommandType]int{}
	}
	e.calls[command.Type]++
	e.mu.Unlock()
	result := []byte(`{"observed":true}`)
	return agentproto.CommandResult{
		CommandID: command.ID, NodeID: command.NodeID, State: agentproto.StateSucceeded,
		Result: result, ResultSHA256: agentproto.Digest(result),
	}
}

func TestAgentServerEnrollmentMTLSCommandAndRevocation(t *testing.T) {
	f := newControlFixture(t)
	// TLS verifies certificates against wall-clock time. Keep this integration
	// fixture aligned with it so its 24-hour enrollment certificate cannot age
	// out merely because the suite's deterministic default date has passed.
	f.now = time.Now().UTC()
	*f.clock = f.now
	dir := t.TempDir()
	certFile, keyFile, caFile := writeTestServerCertificate(t, dir)
	audits := audit.NewRepository(f.db, secret.NewRedactor())
	server, err := NewAgentServer(AgentServerConfig{
		CertFile: certFile, KeyFile: keyFile, Enrollment: f.enroll,
		Commands: mustCommands(t, f), Nodes: f.nodes, Audits: audits,
		Now: func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewUnstartedServer(server.Handler())
	httpServer.TLS = server.TLSConfig()
	httpServer.StartTLS()
	defer httpServer.Close()

	token, plaintext, err := f.enroll.CreateToken(context.Background(), f.nodeID, "e2e", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = token
	agentDir := filepath.Join(dir, "agent")
	agentCfg := agent.Config{
		DataDir: agentDir, NodeID: f.nodeID, ControlURL: httpServer.URL,
		ControlCAFile: caFile, CertFile: filepath.Join(agentDir, "identity", "agent.crt"),
		KeyFile: filepath.Join(agentDir, "identity", "agent.key"), TLSDir: filepath.Join(agentDir, "tls"),
		AgentVersion: "test", CacheMaxBatches: 100, PollWait: "2s", TrafficInterval: "5s",
	}
	tokenFile := filepath.Join(dir, "enrollment.token")
	if err := os.WriteFile(tokenFile, []byte(plaintext+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agentCfg.EnrollmentTokenFile = tokenFile
	if _, err := agent.Enroll(context.Background(), agentCfg); err != nil {
		t.Fatalf("agent enroll: %v", err)
	}
	node, err := f.nodes.Find(context.Background(), f.nodeID)
	if err != nil || !node.AgentManaged {
		t.Fatalf("node after enrollment = %+v, %v", node, err)
	}

	// TLS 1.2 must be rejected by the dedicated listener.
	badTLS := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
		RootCAs: poolFromFile(t, caFile), InsecureSkipVerify: false,
	}}}
	if response, err := badTLS.Get(httpServer.URL + "/agent/v1/poll"); err == nil {
		response.Body.Close()
		t.Fatal("TLS 1.2 was accepted")
	}
	// No client certificate is rejected for polling.
	noCert := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: poolFromFile(t, caFile),
	}}}
	request, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/agent/v1/poll",
		strings.NewReader(`{"node_id":"`+f.nodeID+`","agent_version":"x","capabilities":{},"last_fencing_token":0,"traffic_backlog":0}`))
	request.Header.Set("Content-Type", "application/json")
	if response, err := noCert.Do(request); err != nil {
		t.Fatalf("no-cert request: %v", err)
	} else {
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("no-cert status = %d", response.StatusCode)
		}
		response.Body.Close()
	}

	store, err := agent.OpenStore(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	executor := &runnerExecutor{}
	runner, err := agent.NewRunner(agent.RunnerConfig{
		Config: agentCfg, Store: store, Executor: executor, Now: func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	time.Sleep(150 * time.Millisecond)

	commands := mustCommands(t, f)
	if _, err := commands.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandObserveStatus,
		Payload: map[string]any{},
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	var state string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_ = f.db.QueryRow(`SELECT state FROM agent_commands ORDER BY created_at_ms DESC LIMIT 1`).Scan(&state)
		if state == "SUCCEEDED" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if state != "SUCCEEDED" {
		t.Fatalf("command state = %s, want SUCCEEDED", state)
	}
	executor.mu.Lock()
	if executor.calls[agentproto.CommandObserveStatus] != 1 {
		t.Errorf("executor calls = %+v", executor.calls)
	}
	executor.mu.Unlock()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop")
	}

	if _, err := f.enroll.RevokeNode(context.Background(), f.nodeID, "test revocation"); err != nil {
		t.Fatal(err)
	}
	client, err := agent.NewClient(agentCfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Poll(context.Background(), agentproto.PollRequest{NodeID: f.nodeID}); err == nil {
		t.Fatal("a revoked certificate was accepted")
	}
}

func mustCommands(t *testing.T, f *controlFixture) *CommandService {
	t.Helper()
	service, err := NewCommandService(f.db, controlKeyring(t), nil, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func poolFromFile(t *testing.T, path string) *x509.CertPool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		t.Fatal("no certificate in file")
	}
	return pool
}

func TestRotatingCertificateKeepsValidPairDuringRenewal(t *testing.T) {
	cert, key, _ := writeTestServerCertificate(t, t.TempDir())
	nextCert, nextKey, _ := writeTestServerCertificate(t, t.TempDir())
	first, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	load := rotatingCertificate(cert, key, first)
	old, _ := load(nil)
	if err := os.Rename(nextCert, cert); err != nil {
		t.Fatal(err)
	}
	if got, _ := load(nil); got != old {
		t.Fatal("accepted mismatched pair")
	}
	if err := os.Rename(nextKey, key); err != nil {
		t.Fatal(err)
	}
	if got, _ := load(nil); got == old {
		t.Fatal("new certificate not loaded")
	}
}
