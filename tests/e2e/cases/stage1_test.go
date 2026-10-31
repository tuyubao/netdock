//go:build e2e

package cases

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/secret"
	e2esupervisor "netdock/tests/e2e/supervisor"
)

// fixedAPIPortMu serializes tests that need the fixed Xray API port.
var fixedAPIPortMu sync.Mutex

const stage1AdminPassword = "stage1-correct-horse-battery-staple"

type stage1Env struct {
	t                *testing.T
	root             string
	workdir          string
	binary           string
	netdockBin       string
	e2eBin           string
	configPath       string
	dataDir          string
	httpPort         int
	business         int
	xrayPID          int
	netdockPID       int
	netdockCmd       *exec.Cmd
	netdockLog       string
	xrayLog          string
	registry         *e2esupervisor.Registry
	netdockIdentity  *e2esupervisor.ProcessIdentity
	xrayIdentity     *e2esupervisor.ProcessIdentity
	netdockDone      chan struct{}
	netdockWaitErr   error
	healthCert       string
	healthServerName string
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func portFree(port int) bool {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func mustBuild(t *testing.T, root, output, pkg string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", output, pkg)
	cmd.Dir = root
	if outputBytes, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, outputBytes)
	}
}

func writeStage1Certificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func newStage1Env(t *testing.T) *stage1Env {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	workdir := t.TempDir()
	if err := os.Chmod(workdir, 0o700); err != nil {
		t.Fatalf("chmod workdir: %v", err)
	}
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" || !filepath.IsAbs(binary) {
		t.Fatalf("NETDOCK_XRAY_BINARY must be an absolute path")
	}
	fixedAPIPortMu.Lock()
	t.Cleanup(fixedAPIPortMu.Unlock)
	if !portFree(10085) {
		t.Skip("BLOCKED: fixed Xray API port 10085 is occupied by an external process")
	}
	e := &stage1Env{
		t: t, root: root, workdir: workdir, binary: binary,
		httpPort: freePort(t), business: freePort(t),
		netdockBin: filepath.Join(workdir, "netdock"),
		e2eBin:     filepath.Join(workdir, "netdock-e2e"),
		netdockLog: filepath.Join(workdir, "netdock.log"),
		xrayLog:    filepath.Join(workdir, "xray.log"),
		registry:   &e2esupervisor.Registry{},
	}
	e.dataDir = filepath.Join(workdir, "data")
	e.configPath = filepath.Join(workdir, "config.json")
	mustBuild(t, root, e.netdockBin, "./cmd/netdock")
	mustBuild(t, root, e.e2eBin, "./tests/e2e/cmd/netdock-e2e")

	keysDir := filepath.Join(e.dataDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	if err := secret.GenerateMasterKey(filepath.Join(keysDir, secret.KeyFileName(0))); err != nil {
		t.Fatalf("generate master key: %v", err)
	}
	config := map[string]any{
		"data_dir":         e.dataDir,
		"session_secret":   strings.Repeat("s", 32),
		"http_listen":      fmt.Sprintf("127.0.0.1:%d", e.httpPort),
		"xray_binary_path": binary,
		"keys_dir":         keysDir,
	}
	content, _ := json.Marshal(config)
	if err := os.WriteFile(e.configPath, content, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return e
}

func (e *stage1Env) seedDatabase(certPath, keyPath string) {
	e.t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(e.dataDir, "netdock.db"), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000,
	})
	if err != nil {
		e.t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	if err := database.Migrate(context.Background(), db); err != nil {
		e.t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		e.t.Fatalf("insert node: %v", err)
	}
	tlsConfig, _ := json.Marshal(map[string]any{
		"enabled": true, "serverName": "example.com",
		"certificateFile": certPath, "keyFile": keyPath,
		"alpn": []string{"h2", "http/1.1"},
	})
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','node-1','trojan-tls','trojan',1,'127.0.0.1',?,
		        '{"network":"tcp","security":"tls"}', ?, 0,0)`, e.business, string(tlsConfig)); err != nil {
		e.t.Fatalf("insert inbound: %v", err)
	}
}

func (e *stage1Env) writeRuntimeConfig(certPath, keyPath string) string {
	e.t.Helper()
	rendered, err := xray.NewRenderer().Render(core.DesiredConfig{Inbounds: []core.DesiredInbound{{
		Tag: "trojan-tls", Protocol: core.ProtocolTrojan, ListenAddress: "127.0.0.1",
		Port: uint32(e.business), Enabled: true,
		TLS: core.TLSConfig{Enabled: true, ServerName: "example.com",
			CertificatePath: certPath, KeyPath: keyPath, ALPN: []string{"h2", "http/1.1"}},
	}}})
	if err != nil {
		e.t.Fatalf("render runtime config: %v", err)
	}
	runtimeDir := filepath.Join(e.dataDir, "config", "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		e.t.Fatalf("mkdir runtime: %v", err)
	}
	path := filepath.Join(runtimeDir, "current.json")
	if err := os.WriteFile(path, rendered.Content, 0o600); err != nil {
		e.t.Fatalf("write runtime config: %v", err)
	}
	return path
}

func (e *stage1Env) bootstrapAdmin() {
	e.t.Helper()
	cmd := exec.Command(e.netdockBin, "admin", "create", "--username", "admin", "--config", e.configPath)
	cmd.Stdin = strings.NewReader(stage1AdminPassword + "\n")
	output, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("admin bootstrap: %v\n%s", err, output)
	}
	if strings.Contains(string(output), stage1AdminPassword) {
		e.t.Fatal("admin bootstrap leaked the password")
	}
}

func (e *stage1Env) startNetDock(runtimeConfig string) {
	e.t.Helper()
	cmd := exec.Command(e.e2eBin)
	cmd.Env = append(os.Environ(),
		"NETDOCK_CONFIG="+e.configPath,
		"NETDOCK_XRAY_BINARY="+e.binary,
		"NETDOCK_E2E_XRAY_CONFIG="+runtimeConfig,
		"NETDOCK_E2E_XRAY_LOG="+e.xrayLog,
		"NETDOCK_E2E_XRAY_PID_FILE="+filepath.Join(e.workdir, "xray.pid"),
		"NETDOCK_E2E_NETDOCK_PID_FILE="+filepath.Join(e.workdir, "netdock.pid"),
		"NETDOCK_E2E_WORKDIR="+e.workdir,
	)
	if e.healthCert != "" {
		cmd.Env = append(cmd.Env,
			"NETDOCK_E2E_TLS_CERT="+e.healthCert,
			"NETDOCK_E2E_TLS_SERVER_NAME="+e.healthServerName,
		)
	}
	logFile, err := os.OpenFile(e.netdockLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		e.t.Fatalf("open netdock log: %v", err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		e.t.Fatalf("start netdock-e2e: %v", err)
	}
	e.netdockCmd = cmd
	e.netdockPID = cmd.Process.Pid
	e.netdockDone = make(chan struct{})
	go func() {
		e.netdockWaitErr = cmd.Wait()
		close(e.netdockDone)
	}()
	e.t.Cleanup(func() { _ = logFile.Close() })
	e.t.Cleanup(e.cleanupProcesses)
	e.netdockIdentity = e.registerIdentity(e.t, e.netdockPID, "netdock")
	e.waitForFile(filepath.Join(e.workdir, "xray.pid"), 10*time.Second)
	e.xrayPID = readPID(e.t, filepath.Join(e.workdir, "xray.pid"))
	e.xrayIdentity = e.registerIdentity(e.t, e.xrayPID, "xray")
	e.waitForFile(filepath.Join(e.workdir, "netdock.pid"), 10*time.Second)
	if got := readPID(e.t, filepath.Join(e.workdir, "netdock.pid")); got != e.netdockPID {
		e.t.Fatalf("netdock pid file = %d, process = %d", got, e.netdockPID)
	}
}

// cleanupProcesses is the last-resort cleanup. It stops NetDock first, through
// the registered identity, so its supervised Xray child stops gracefully;
// then it terminates any still-live registered Xray identity. Every signal is
// re-verified by Registry; an identity that changed is never signalled.
// registerIdentity retries the verified /proc identity read briefly after a
// process starts: execve and /proc visibility can be a few scheduler ticks
// apart. The identity checks themselves are unchanged.
func (e *stage1Env) registerIdentity(t *testing.T, pid int, label string) *e2esupervisor.ProcessIdentity {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		identity, err := e.registry.Register(pid, e.workdir)
		if err == nil {
			return identity
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("register %s process %d: %v", label, pid, lastErr)
	return nil
}

func (e *stage1Env) cleanupProcesses() {
	if e.registry == nil {
		return
	}
	if e.netdockIdentity != nil {
		if e.netdockIdentity.Alive() {
			used, err := e.registry.Terminate(e.netdockPID, 15*time.Second)
			if err != nil {
				e.t.Logf("cleanup: netdock pid %d termination failed: %v", e.netdockPID, err)
			} else {
				e.t.Logf("cleanup: netdock pid %d termination=%s", e.netdockPID, used)
			}
		}
		if e.netdockDone != nil {
			select {
			case <-e.netdockDone:
			case <-time.After(5 * time.Second):
				e.t.Logf("cleanup: netdock pid %d was not reaped", e.netdockPID)
			}
		}
	}
	if e.xrayIdentity != nil && e.xrayIdentity.Alive() {
		used, err := e.registry.Terminate(e.xrayPID, 5*time.Second)
		if err != nil {
			e.t.Logf("cleanup: xray pid %d termination failed: %v", e.xrayPID, err)
		} else {
			e.t.Logf("cleanup: xray pid %d termination=%s", e.xrayPID, used)
		}
	}
	for _, entry := range e.registry.Cleanup(e.workdir) {
		e.t.Logf("cleanup: %s", entry)
	}
}

// stopNetDockGracefully sends SIGTERM through the registered identity, waits
// for exit, and requests SIGKILL only after the timeout. It returns which
// signal ended the process so the test can assert graceful termination.
func (e *stage1Env) stopNetDockGracefully(t *testing.T, timeout time.Duration) string {
	t.Helper()
	used, err := e.registry.Terminate(e.netdockPID, timeout)
	if err != nil {
		t.Fatalf("terminate netdock pid %d: %v", e.netdockPID, err)
	}
	if used == e2esupervisor.TerminationNone {
		t.Fatalf("netdock pid %d was not running before termination", e.netdockPID)
	}
	select {
	case <-e.netdockDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("netdock pid %d was not reaped after %s", e.netdockPID, used)
	}
	return used
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid in %s", path)
	}
	return pid
}

func (e *stage1Env) waitForFile(path string, timeout time.Duration) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s", path)
}

func (e *stage1Env) httpClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Second}
}

func (e *stage1Env) get(path string, cookie string) (int, string) {
	request, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+path, nil)
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := e.httpClient().Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func (e *stage1Env) waitForStatus(path string, want int, timeout time.Duration) (int, string) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	var lastCode int
	var lastBody string
	for time.Now().Before(deadline) {
		lastCode, lastBody = e.get(path, "")
		if lastCode == want {
			return lastCode, lastBody
		}
		time.Sleep(200 * time.Millisecond)
	}
	return lastCode, lastBody
}

func (e *stage1Env) verifyListener(port, pid int) {
	e.t.Helper()
	output, err := exec.Command("ss", "-ltnp").CombinedOutput()
	if err != nil {
		e.t.Fatalf("ss: %v", err)
	}
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, fmt.Sprintf(":%d ", port)) && strings.Contains(line, fmt.Sprintf("pid=%d,", pid)) {
			return
		}
	}
	e.t.Fatalf("cannot prove listener :%d belongs to pid %d\n%s", port, pid, output)
}

func TestStage1RealProcessLifecycle(t *testing.T) {
	e := newStage1Env(t)
	certPath, keyPath := writeStage1Certificate(t, e.workdir)
	e.seedDatabase(certPath, keyPath)
	runtimeConfig := e.writeRuntimeConfig(certPath, keyPath)
	e.bootstrapAdmin()
	e.startNetDock(runtimeConfig)
	if e.xrayIdentity == nil || e.netdockIdentity == nil {
		t.Fatal("the test processes were not registered with verified identities")
	}
	cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", e.xrayPID))
	if !strings.Contains(string(cmdline), runtimeConfig) {
		t.Fatalf("the Xray process does not reference the runtime configuration: %q", cmdline)
	}
	t.Logf("xray pid=%d exe=%s config=%s", e.xrayIdentity.PID, e.xrayIdentity.Exe, runtimeConfig)
	t.Logf("netdock pid=%d exe=%s http_port=%d business_port=%d", e.netdockIdentity.PID, e.netdockIdentity.Exe, e.httpPort, e.business)

	liveCode, liveBody := e.waitForStatus("/health/live", http.StatusOK, 30*time.Second)
	if liveCode != http.StatusOK {
		t.Fatalf("live = %d %s\n%s", liveCode, liveBody, tail(e.netdockLog))
	}
	e.verifyListener(10085, e.xrayPID)
	e.verifyListener(e.httpPort, e.netdockPID)
	readyCode, readyBody := e.waitForStatus("/health/ready", http.StatusOK, 60*time.Second)
	if readyCode != http.StatusOK {
		t.Fatalf("ready = %d %s\nnetdock:\n%s\nxray:\n%s", readyCode, readyBody, tail(e.netdockLog), tail(e.xrayLog))
	}
	t.Logf("live=%d %s", liveCode, strings.TrimSpace(liveBody))
	t.Logf("ready=%d %s", readyCode, strings.TrimSpace(readyBody))

	loginBody := []byte(fmt.Sprintf(`{"username":"admin","password":%q}`, stage1AdminPassword))
	response, err := e.httpClient().Post("http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	loginRaw, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login = %d %s\n%s", response.StatusCode, loginRaw, tail(e.netdockLog))
	}
	var loginParsed struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(loginRaw, &loginParsed); err != nil || loginParsed.CSRFToken == "" {
		t.Fatalf("login response lacks CSRF: %s", loginRaw)
	}
	var sessionCookie string
	for _, header := range response.Header.Values("Set-Cookie") {
		if strings.Contains(header, "netdock_session=") {
			sessionCookie = strings.SplitN(header, ";", 2)[0]
			for _, attr := range []string{"HttpOnly", "Secure", "SameSite=Strict"} {
				if !strings.Contains(header, attr) {
					t.Fatalf("session cookie lacks %s: %s", attr, header)
				}
			}
		}
	}
	if sessionCookie == "" {
		t.Fatalf("login returned no session cookie: %v", response.Header)
	}
	if code, body := e.get("/api/v1/auth/me", sessionCookie); code != http.StatusOK {
		t.Fatalf("me = %d %s", code, body)
	} else {
		t.Logf("authenticated me=%d", code)
	}
	if code, body := e.get("/api/v1/inbounds", sessionCookie); code != http.StatusOK {
		t.Fatalf("inbounds = %d %s", code, body)
	} else {
		t.Logf("authenticated inbounds=%d", code)
	}

	logout, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/auth/logout", nil)
	logout.Header.Set("Cookie", sessionCookie)
	logout.Header.Set("X-CSRF-Token", loginParsed.CSRFToken)
	logoutResponse, err := e.httpClient().Do(logout)
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	logoutResponse.Body.Close()
	if logoutResponse.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d", logoutResponse.StatusCode)
	}
	t.Logf("logout=%d", logoutResponse.StatusCode)
	if code, _ := e.get("/api/v1/auth/me", sessionCookie); code != http.StatusUnauthorized {
		t.Fatalf("me after logout = %d, want 401", code)
	} else {
		t.Logf("me after logout=%d", code)
	}

	if err := e.registry.Signal(e.xrayPID, syscall.SIGTERM); err != nil {
		t.Fatalf("stop xray pid %d: %v", e.xrayPID, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var downCode int
	for time.Now().Before(deadline) {
		downCode, _ = e.get("/health/ready", "")
		if downCode == http.StatusServiceUnavailable {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if downCode != http.StatusServiceUnavailable {
		t.Fatalf("ready with Xray down = %d, want 503", downCode)
	}
	t.Logf("ready with Xray down=%d", downCode)
	loginDown, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/auth/login", bytes.NewReader(loginBody))
	loginDown.Header.Set("Content-Type", "application/json")
	loginResponse, err := e.httpClient().Do(loginDown)
	if err != nil {
		t.Fatalf("login while Xray down: %v", err)
	}
	loginRaw, _ = io.ReadAll(loginResponse.Body)
	loginResponse.Body.Close()
	if loginResponse.StatusCode != http.StatusOK {
		t.Fatalf("login while Xray down = %d %s", loginResponse.StatusCode, loginRaw)
	}
	for _, header := range loginResponse.Header.Values("Set-Cookie") {
		if strings.Contains(header, "netdock_session=") {
			sessionCookie = strings.SplitN(header, ";", 2)[0]
		}
	}
	if code, body := e.get("/api/v1/inbounds", sessionCookie); code != http.StatusOK {
		t.Fatalf("inbounds while Xray down = %d %s", code, body)
	} else {
		t.Logf("management inbounds while Xray down=%d", code)
	}

	used := e.stopNetDockGracefully(t, 30*time.Second)
	if used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock required %s; graceful SIGTERM did not terminate it", used)
	}
	if e.netdockIdentity.Alive() {
		t.Fatal("NetDock process survived SIGTERM")
	}
	time.Sleep(300 * time.Millisecond)
	if e.xrayIdentity.Alive() {
		t.Fatal("the test Xray survived the NetDock shutdown")
	}
	if !portFree(10085) {
		t.Fatal("port 10085 is still bound after cleanup")
	}
	if !portFree(e.httpPort) {
		t.Fatal("management port is still bound after cleanup")
	}
	t.Logf("graceful exit: netdock pid=%d gone (termination=%s), ports 10085 and %d released", e.netdockPID, used, e.httpPort)
}

func tail(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	const limit = 4000
	if len(content) > limit {
		content = content[len(content)-limit:]
	}
	return string(content)
}

var _ = sql.ErrNoRows
