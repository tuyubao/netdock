package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"netdock/internal/agent"
	"netdock/internal/agentproto"
	"netdock/internal/auth"
	"netdock/internal/bootstrap"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/health"
	"netdock/internal/process"
	"netdock/internal/secret"
)

func requireXrayBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" || !filepath.IsAbs(binary) {
		t.Skip("NETDOCK_XRAY_BINARY is not set")
	}
	if _, err := os.Stat(binary); err != nil {
		t.Skip("NETDOCK_XRAY_BINARY does not exist")
	}
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:10085", 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skip("the fixed Xray API port 10085 is already in use")
	}
	return binary
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func writeE2ETLSPair(t *testing.T, dir, name string, hosts []string, ips []net.IP) (*x509.CertPool, string, string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:    hosts, IPAddresses: ips, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath := filepath.Join(dir, name+".crt")
	keyPath := filepath.Join(dir, name+".key")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return pool, certPath, keyPath
}

// testXrayController manages an isolated Xray process for the Agent.
type testXrayController struct {
	mu         sync.Mutex
	binary     string
	configPath string
	assetDir   string
	logDir     string
	cmd        *exec.Cmd
	started    time.Time
	logs       []*os.File
}

func (c *testXrayController) status() (int, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd == nil || c.cmd.Process == nil {
		return 0, time.Time{}, false
	}
	if err := syscall.Kill(c.cmd.Process.Pid, 0); err != nil {
		return 0, time.Time{}, false
	}
	return c.cmd.Process.Pid, c.started, true
}

func (c *testXrayController) Status(context.Context) (core.ProcessStatus, error) {
	pid, started, running := c.status()
	return core.ProcessStatus{Running: running, PID: pid, StartedAt: started}, nil
}

func (c *testXrayController) Restart(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = c.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = c.cmd.Process.Kill()
			<-done
		}
		c.cmd = nil
	}
	if _, err := os.Stat(c.configPath); err != nil {
		return fmt.Errorf("no active Xray config: %w", err)
	}
	logFile, err := os.Create(filepath.Join(c.logDir, fmt.Sprintf("xray-%d.log", time.Now().UnixNano())))
	if err != nil {
		return err
	}
	c.logs = append(c.logs, logFile)
	cmd := exec.Command(c.binary, "run", "-c", c.configPath)
	cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+c.assetDir)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		return err
	}
	c.cmd = cmd
	c.started = time.Now()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:10085", 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			return fmt.Errorf("Xray exited before the API became reachable")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return fmt.Errorf("Xray API did not become reachable")
}

func (c *testXrayController) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
		_ = c.cmd.Wait()
	}
	for _, file := range c.logs {
		_ = file.Close()
	}
}

type testIdentityProbe struct {
	controller *testXrayController
}

func (p testIdentityProbe) Probe(context.Context) (core.CoreProcessIdentity, error) {
	pid, started, running := p.controller.status()
	if !running {
		return core.CoreProcessIdentity{}, fmt.Errorf("xray is not running")
	}
	return core.CoreProcessIdentity{PID: pid, BootID: "test-boot", StartTicks: uint64(started.UnixNano()), StartedAt: started}, nil
}

type apiSession struct {
	cookie *http.Cookie
	csrf   string
}

func e2eAPI(t *testing.T, method, url string, body []byte, session *apiSession) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", fmt.Sprintf("e2e-%d", time.Now().UnixNano()))
	if session != nil {
		request.AddCookie(session.cookie)
		request.Header.Set("X-CSRF-Token", session.csrf)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	payload := make([]byte, 0, 4096)
	buffer := make([]byte, 4096)
	for {
		n, err := response.Body.Read(buffer)
		payload = append(payload, buffer[:n]...)
		if err != nil {
			break
		}
	}
	return response.StatusCode, payload
}

func TestControlAgentMillisecondSoftwareE2E(t *testing.T) {
	binary := requireXrayBinary(t)
	root := t.TempDir()
	controlDir := filepath.Join(root, "control")
	agentDir := filepath.Join(root, "agent")
	if err := os.MkdirAll(filepath.Join(controlDir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secret.GenerateMasterKey(filepath.Join(controlDir, "keys", "master.1.key")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{controlDir, agentDir, filepath.Join(agentDir, "tls")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Server certificate for the Agent listener and the inbound certificate
	// used by the Agent-local Xray process are separate.
	_, serverCert, serverKey := writeE2ETLSPair(t, filepath.Join(root, "control-tls"), "control", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
	inboundPool, inboundCert, inboundKey := writeE2ETLSPair(t, filepath.Join(agentDir, "tls"), "inbound", []string{"edge.example.com"}, nil)
	_ = inboundPool
	// Copy the inbound material to the portable reference names.
	certBytes, _ := os.ReadFile(inboundCert)
	keyBytes, _ := os.ReadFile(inboundKey)
	if err := os.WriteFile(filepath.Join(agentDir, "tls", "cert.pem"), certBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "tls", "key.pem"), keyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	managementPort := freePort(t)
	agentPort := freePort(t)
	controlConfig := fmt.Sprintf(`{
		"data_dir":%q,
		"session_secret":"control-agent-e2e-session-secret-0123456789",
		"http_listen":"127.0.0.1:%d",
		"keys_dir":%q,
		"tls_dir":%q,
		"mode":"control",
		"agent_listen":"127.0.0.1:%d",
		"agent_tls_cert_file":%q,
		"agent_tls_key_file":%q,
		"xray_binary_path":%q
	}`, controlDir, managementPort, filepath.Join(controlDir, "keys"), filepath.Join(controlDir, "tls"), agentPort, serverCert, serverKey, binary)
	configPath := filepath.Join(root, "control.json")
	if err := os.WriteFile(configPath, []byte(controlConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := bootstrap.LoadConfigFrom(configPath)
	if err != nil {
		t.Fatalf("control config: %v", err)
	}
	// Bootstrap admin before the app opens its listener.
	db, err := database.Open(database.Config{Path: cfg.DBPath(), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	adminRepo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		t.Fatal(err)
	}
	const password = "control agent e2e password"
	if _, err := adminRepo.Create(context.Background(), "owner", password); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	app, err := bootstrap.NewApp(cfg)
	if err != nil {
		t.Fatalf("control app: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	appDone := make(chan error, 1)
	go func() { appDone <- app.Run(ctx) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", managementPort)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(base + "/health/live")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	code, body := e2eAPI(t, http.MethodPost, base+"/api/v1/auth/login",
		[]byte(`{"username":"owner","password":"`+password+`"}`), nil)
	if code != http.StatusOK {
		t.Fatalf("login = %d %s", code, body)
	}
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(body, &login)
	// Extract cookies from a fresh login with a cookie jar.
	jarClient := &http.Client{}
	loginRequest, _ := http.NewRequest(http.MethodPost, base+"/api/v1/auth/login", strings.NewReader(`{"username":"owner","password":"`+password+`"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	loginResponse, err := jarClient.Do(loginRequest)
	if err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, cookie := range loginResponse.Cookies() {
		if cookie.Name == "netdock_session" {
			sessionCookie = cookie
		}
	}
	loginPayload := make([]byte, 0, 1024)
	buffer := make([]byte, 1024)
	for {
		n, readErr := loginResponse.Body.Read(buffer)
		loginPayload = append(loginPayload, buffer[:n]...)
		if readErr != nil {
			break
		}
	}
	loginResponse.Body.Close()
	if sessionCookie == nil {
		t.Fatal("login did not set a session cookie")
	}
	var secondLogin struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(loginPayload, &secondLogin)
	session := &apiSession{cookie: sessionCookie, csrf: secondLogin.CSRF}

	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes",
		[]byte(`{"name":"edge-1","advertised_host":"edge.example.com"}`), session)
	if code != http.StatusCreated {
		t.Fatalf("create node = %d %s", code, body)
	}
	var node struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &node)
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v1/inbounds", []byte(fmt.Sprintf(`{
		"node_id":%q,"tag":"trojan-tls","protocol":"TROJAN","listen_address":"0.0.0.0",
		"listen_port":18443,"advertised_port":443,"enabled":true,
		"tls":{"server_name":"edge.example.com","certificate_ref":"cert.pem","key_ref":"key.pem","alpn":["h2"]}
	}`, node.ID)), session)
	if code != http.StatusCreated {
		t.Fatalf("create inbound = %d %s", code, body)
	}
	var inbound struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &inbound)

	// Enroll the Agent.
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes/"+node.ID+"/enrollment-tokens",
		[]byte(`{"label":"e2e","ttl_seconds":3600}`), session)
	if code != http.StatusCreated {
		t.Fatalf("enrollment token = %d %s", code, body)
	}
	var enrollment struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &enrollment)
	tokenFile := filepath.Join(root, "enroll.token")
	if err := os.WriteFile(tokenFile, []byte(enrollment.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agentCfg := agent.Config{
		DataDir: agentDir, NodeID: node.ID, ControlURL: fmt.Sprintf("https://127.0.0.1:%d", agentPort),
		ControlCAFile: serverCert, EnrollmentTokenFile: tokenFile,
		CertFile: filepath.Join(agentDir, "identity", "agent.crt"),
		KeyFile:  filepath.Join(agentDir, "identity", "agent.key"),
		TLSDir:   filepath.Join(agentDir, "tls"), XrayBinaryPath: binary,
		AgentVersion: "e2e", CacheMaxBatches: 1000, PollWait: "2s", TrafficInterval: "2s",
	}
	// Agent config normalization is unexported; LoadConfig is the normal path.
	agentConfigPath := filepath.Join(root, "agent.json")
	encodedConfig, _ := json.Marshal(agentCfg)
	if err := os.WriteFile(agentConfigPath, encodedConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	loadedAgentCfg, err := agent.LoadConfig(agentConfigPath)
	if err != nil {
		t.Fatalf("agent config: %v", err)
	}
	if _, err := agent.Enroll(context.Background(), loadedAgentCfg); err != nil {
		t.Fatalf("agent enroll: %v", err)
	}
	// Build the real local executor with an isolated Xray process controller.
	controller := &testXrayController{binary: binary,
		configPath: filepath.Join(agentDir, "config", "active.json"),
		assetDir:   filepath.Dir(binary), logDir: root}
	version, err := process.NewBinaryVersionProbe(process.VersionProbeConfig{BinaryPath: binary})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := xray.New(xray.Config{VersionProbe: version})
	if err != nil {
		t.Fatal(err)
	}
	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary})
	if err != nil {
		t.Fatal(err)
	}
	pool, _, _ := writeE2ETLSPair(t, filepath.Join(agentDir, "trust"), "inbound", []string{"edge.example.com"}, nil)
	// The canary must trust the inbound certificate; build the pool from the
	// actual file used by Xray.
	inboundPEM, _ := os.ReadFile(filepath.Join(agentDir, "tls", "cert.pem"))
	canaryPool := x509.NewCertPool()
	canaryPool.AppendCertsFromPEM(inboundPEM)
	_ = pool
	healthFactory := func(serverName string) agent.HealthChecker {
		checker, err := health.NewChecker(health.CheckerConfig{
			Controller: controller, Version: version, AllowedVersions: xray.SupportedCoreVersions,
			Users: adapter, Stats: adapter, Listeners: &health.ProcListenerInspector{},
			Canary: health.NewTLSCanary(3*time.Second, serverName, canaryPool),
		})
		if err != nil {
			t.Fatalf("health checker: %v", err)
		}
		return checker
	}
	store, err := agent.OpenStore(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sampler, err := agent.NewTrafficSampler(store, adapter, testIdentityProbe{controller: controller},
		node.ID, 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := agent.NewLocalExecutor(agent.LocalExecutorConfig{
		StateDir: agentDir, TLSDir: filepath.Join(agentDir, "tls"),
		Controller: controller, Users: adapter, Stats: adapter,
		Validator: validator, Version: version, HealthFactory: healthFactory, Traffic: sampler,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := agent.NewRunner(agent.RunnerConfig{
		Config: loadedAgentCfg, Store: store, Executor: executor, Traffic: sampler,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentCtx, agentCancel := context.WithCancel(ctx)
	defer agentCancel()
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- runner.Run(agentCtx) }()
	defer func() {
		agentCancel()
		controller.stop()
		select {
		case <-runnerDone:
		case <-time.After(5 * time.Second):
		}
	}()

	t.Logf("node id = %s", node.ID)
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes/"+node.ID+"/config/deploy", []byte(`{}`), session)
	t.Logf("deploy response = %d %s", code, body)
	if code != http.StatusAccepted {
		t.Fatalf("remote deploy = %d %s", code, body)
	}

	// The deployment becomes ACTIVE only after the Agent's authoritative
	// healthy observation is converged by the Control result worker.
	deadline = time.Now().Add(60 * time.Second)
	var deploymentState string
	for time.Now().Before(deadline) {
		code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/deployments", nil, session)
		if code == http.StatusOK {
			var list struct {
				Deployments []struct {
					State string `json:"state"`
				} `json:"deployments"`
			}
			_ = json.Unmarshal(body, &list)
			for _, item := range list.Deployments {
				deploymentState = item.State
			}
			if deploymentState == "ACTIVE" {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if deploymentState != "ACTIVE" {
		code, cmds := e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/commands", nil, session)
		t.Logf("commands = %d %s", code, cmds)
		code, deploys := e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/deployments", nil, session)
		t.Logf("deployments = %d %s", code, deploys)
		logs, _ := filepath.Glob(filepath.Join(root, "xray-*.log"))
		for _, logPath := range logs {
			content, _ := os.ReadFile(logPath)
			t.Logf("xray log %s: %s", logPath, content)
		}
		t.Fatalf("deployment state = %s, want ACTIVE", deploymentState)
	}
	if pid, _, running := controller.status(); !running || pid <= 0 {
		t.Fatal("the isolated Xray process is not running")
	}
	// The Agent samples the real Xray counters and uploads an idempotent batch
	// over mTLS; Control persists the batch in agent_traffic_batches.
	trafficDB, err := database.Open(database.Config{Path: cfg.DBPath(), MaxOpenConns: 1, MaxIdleConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatal(err)
	}
	trafficDeadline := time.Now().Add(20 * time.Second)
	trafficBatches := 0
	for time.Now().Before(trafficDeadline) {
		_ = trafficDB.QueryRow(`SELECT COUNT(*) FROM agent_traffic_batches WHERE node_id = ?`, node.ID).Scan(&trafficBatches)
		if trafficBatches > 0 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	_ = trafficDB.Close()
	if trafficBatches == 0 {
		t.Fatal("the Agent did not upload a traffic batch")
	}

	// Create a user and let the Control remote sync + Agent reconcile converge.
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v1/users", []byte(fmt.Sprintf(`{
		"node_id":%q,"inbound_id":%q,"display_name":"e2e-user","protocol":"TROJAN","secret":"e2e-user-secret"
	}`, node.ID, inbound.ID)), session)
	if code != http.StatusCreated {
		t.Fatalf("create user = %d %s", code, body)
	}
	deadline = time.Now().Add(60 * time.Second)
	var syncState string
	for time.Now().Before(deadline) {
		code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/users", nil, session)
		if code == http.StatusOK && strings.Contains(string(body), `"sync_state":"IN_SYNC"`) {
			syncState = "IN_SYNC"
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if syncState != "IN_SYNC" {
		t.Fatalf("user did not converge: %s", body)
	}
	// The real listener is reachable and the Agent observed the node.
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:18443", 2*time.Second); err != nil {
		t.Fatalf("inbound listener is not reachable: %v", err)
	} else {
		_ = conn.Close()
	}
	code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/status", nil, session)
	if code != http.StatusOK || !strings.Contains(string(body), `"agent_status":"ONLINE"`) {
		t.Fatalf("node status = %d %s", code, body)
	}

	// A second, isolated Agent uses the same Control but a fake executor. It
	// proves enrollment, routing and revocation isolation without a second
	// fixed-loopback Xray API instance on one VM.
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes",
		[]byte(`{"name":"edge-2","advertised_host":"edge2.example.com"}`), session)
	if code != http.StatusCreated {
		t.Fatalf("create node2 = %d %s", code, body)
	}
	var node2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &node2)
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes/"+node2.ID+"/enrollment-tokens",
		[]byte(`{"label":"e2e-2","ttl_seconds":3600}`), session)
	if code != http.StatusCreated {
		t.Fatalf("node2 enrollment = %d %s", code, body)
	}
	var enrollment2 struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &enrollment2)
	agent2Dir := filepath.Join(root, "agent2")
	if err := os.MkdirAll(agent2Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	token2File := filepath.Join(root, "enroll2.token")
	if err := os.WriteFile(token2File, []byte(enrollment2.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agent2Cfg := agent.Config{
		DataDir: agent2Dir, NodeID: node2.ID, ControlURL: fmt.Sprintf("https://127.0.0.1:%d", agentPort),
		ControlCAFile: serverCert, EnrollmentTokenFile: token2File,
		CertFile: filepath.Join(agent2Dir, "identity", "agent.crt"),
		KeyFile:  filepath.Join(agent2Dir, "identity", "agent.key"),
		TLSDir:   filepath.Join(agent2Dir, "tls"), AgentVersion: "e2e-2",
		CacheMaxBatches: 1000, PollWait: "2s", TrafficInterval: "60s",
	}
	agent2ConfigPath := filepath.Join(root, "agent2.json")
	encoded2, _ := json.Marshal(agent2Cfg)
	if err := os.WriteFile(agent2ConfigPath, encoded2, 0o600); err != nil {
		t.Fatal(err)
	}
	loadedAgent2Cfg, err := agent.LoadConfig(agent2ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Enroll(context.Background(), loadedAgent2Cfg); err != nil {
		t.Fatalf("agent2 enroll: %v", err)
	}
	store2, err := agent.OpenStore(agent2Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	runner2, err := agent.NewRunner(agent.RunnerConfig{
		Config: loadedAgent2Cfg, Store: store2, Executor: fakeAgentExecutor{},
	})
	if err != nil {
		t.Fatal(err)
	}
	agent2Ctx, agent2Cancel := context.WithCancel(ctx)
	defer agent2Cancel()
	go func() { _ = runner2.Run(agent2Ctx) }()
	code, body = e2eAPI(t, http.MethodPost, base+"/api/v2/nodes/"+node2.ID+"/runtime/observe", []byte(`{}`), session)
	if code != http.StatusAccepted {
		t.Fatalf("node2 observe = %d %s", code, body)
	}
	deadline = time.Now().Add(20 * time.Second)
	observed := false
	for time.Now().Before(deadline) {
		code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node2.ID+"/commands", nil, session)
		if code == http.StatusOK && strings.Contains(string(body), `"state":"SUCCEEDED"`) {
			observed = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !observed {
		t.Fatalf("node2 command did not succeed: %s", body)
	}
	// Node 1's command list never contains node 2 commands.
	code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/commands", nil, session)
	if strings.Contains(string(body), node2.ID) {
		t.Fatalf("node1 command list leaked node2: %s", body)
	}
	// The node2 certificate cannot claim node1 identity.
	client2, err := agent.NewClient(loadedAgent2Cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client2.Poll(context.Background(), agentproto.PollRequest{NodeID: node.ID}); err == nil {
		t.Fatal("a client certificate was accepted for another node")
	}
	// Revoking node2 certificates rejects its next poll immediately.
	code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node2.ID+"/certificates", nil, session)
	if code != http.StatusOK {
		t.Fatalf("node2 certificates = %d", code)
	}
	var certList struct {
		Certificates []struct {
			Serial string `json:"serial"`
		} `json:"certificates"`
	}
	_ = json.Unmarshal(body, &certList)
	if len(certList.Certificates) == 0 {
		t.Fatal("node2 has no certificate")
	}
	code, body = e2eAPI(t, http.MethodPost,
		base+"/api/v2/nodes/"+node2.ID+"/certificates/"+certList.Certificates[0].Serial+"/revoke",
		[]byte(`{}`), session)
	if code != http.StatusNoContent {
		t.Fatalf("revoke node2 certificate = %d %s", code, body)
	}
	deadline = time.Now().Add(10 * time.Second)
	revokedRejected := false
	for time.Now().Before(deadline) {
		if _, err := client2.Poll(context.Background(), agentproto.PollRequest{NodeID: node2.ID}); err != nil {
			revokedRejected = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !revokedRejected {
		t.Fatal("a revoked node certificate was still accepted")
	}
	// Node 1 remains active and unaffected.
	code, body = e2eAPI(t, http.MethodGet, base+"/api/v2/nodes/"+node.ID+"/status", nil, session)
	if code != http.StatusOK || !strings.Contains(string(body), `"agent_status":"ONLINE"`) {
		t.Fatalf("node1 after node2 revocation = %d %s", code, body)
	}
}

type fakeAgentExecutor struct{}

func (fakeAgentExecutor) Execute(_ context.Context, command agentproto.Command) agentproto.CommandResult {
	payload := json.RawMessage(`{"fake":true}`)
	return agentproto.CommandResult{CommandID: command.ID, NodeID: command.NodeID,
		State: agentproto.StateSucceeded, Result: payload, ResultSHA256: agentproto.Digest(payload)}
}

var _ = tls.VersionTLS13
