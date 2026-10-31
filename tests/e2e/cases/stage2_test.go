//go:build e2e

package cases

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	e2esupervisor "netdock/tests/e2e/supervisor"
	e2etrojan "netdock/tests/e2e/trojan"
)

type echoServer struct {
	listener net.Listener
	addr     string
	mu       sync.Mutex
	conns    []net.Conn
}

func startEchoServer(t *testing.T) *echoServer {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	e := &echoServer{listener: listener, addr: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			e.mu.Lock()
			e.conns = append(e.conns, conn)
			e.mu.Unlock()
			go func() {
				_, _ = io.Copy(conn, conn)
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		e.mu.Lock()
		for _, conn := range e.conns {
			_ = conn.Close()
		}
		e.mu.Unlock()
	})
	return e
}

type stage2Session struct {
	cookie string
	csrf   string
}

func (e *stage1Env) adminLogin(t *testing.T) stage2Session {
	t.Helper()
	body := []byte(fmt.Sprintf(`{"username":"admin","password":%q}`, stage1AdminPassword))
	response, err := e.httpClient().Post("http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	raw, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login = %d %s", response.StatusCode, raw)
	}
	var parsed struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.CSRF == "" {
		t.Fatalf("login response: %s", raw)
	}
	session := stage2Session{csrf: parsed.CSRF}
	for _, header := range response.Header.Values("Set-Cookie") {
		if strings.Contains(header, "netdock_session=") {
			session.cookie = strings.SplitN(header, ";", 2)[0]
		}
	}
	if session.cookie == "" {
		t.Fatal("no session cookie")
	}
	return session
}

func (e *stage1Env) apiDo(t *testing.T, method, path string, body []byte, session stage2Session, idempotencyKey string) (int, []byte) {
	t.Helper()
	request, _ := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+path, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Cookie", session.cookie)
	if method != http.MethodGet {
		request.Header.Set("X-CSRF-Token", session.csrf)
	}
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	response, err := e.httpClient().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, raw
}

type apiUser struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Credentials []struct {
		RuntimeKey      string `json:"runtime_key"`
		DesiredPresent  bool   `json:"desired_present"`
		SyncState       string `json:"sync_state"`
		StoredSyncState string `json:"stored_sync_state"`
		Verified        string `json:"credential_verified"`
		ObservedPresent *bool  `json:"observed_present"`
	} `json:"credentials"`
}

func (e *stage1Env) listUsers(t *testing.T, session stage2Session) (bool, []apiUser) {
	t.Helper()
	code, raw := e.apiDo(t, http.MethodGet, "/api/v1/users?node_id=node-1", nil, session, "")
	if code != http.StatusOK {
		t.Fatalf("list users = %d %s", code, raw)
	}
	var parsed struct {
		RuntimeAvailable bool      `json:"runtime_available"`
		Users            []apiUser `json:"users"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse users: %v", err)
	}
	return parsed.RuntimeAvailable, parsed.Users
}

func (e *stage1Env) waitForUserState(t *testing.T, session stage2Session, name, status, syncState string, desired bool) apiUser {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last apiUser
	for time.Now().Before(deadline) {
		_, users := e.listUsers(t, session)
		for _, user := range users {
			if user.DisplayName != name {
				continue
			}
			last = user
			if user.Status != status || len(user.Credentials) == 0 {
				continue
			}
			credential := user.Credentials[0]
			if credential.DesiredPresent == desired && credential.SyncState == syncState &&
				credential.Verified == "UNVERIFIABLE" && credential.ObservedPresent != nil && *credential.ObservedPresent == desired {
				return user
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("user %s did not reach %s/%s desired=%v; last=%+v\nnetdock:\n%s\nxray:\n%s", name, status, syncState, desired, last, tail(e.netdockLog), tail(e.xrayLog))
	return last
}

func (e *stage1Env) createTrojanUser(t *testing.T, session stage2Session, name, secret, idempotency string) apiUser {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"node_id": "node-1", "inbound_id": "ib-1", "display_name": name,
		"protocol": "TROJAN", "secret": secret,
	})
	code, raw := e.apiDo(t, http.MethodPost, "/api/v1/users", body, session, idempotency)
	if code != http.StatusCreated {
		t.Fatalf("create %s = %d %s", name, code, raw)
	}
	_, users := e.listUsers(t, session)
	for _, user := range users {
		if user.DisplayName == name {
			return user
		}
	}
	t.Fatalf("created user %s is not listed", name)
	return apiUser{}
}

func (e *stage1Env) revokeUser(t *testing.T, session stage2Session, userID, mode string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"mode": mode})
	code, raw := e.apiDo(t, http.MethodPost, "/api/v1/users/"+userID+"/revoke", body, session, "")
	if code != http.StatusAccepted {
		t.Fatalf("revoke %s/%s = %d %s", userID, mode, code, raw)
	}
}

func (e *stage1Env) certPool(t *testing.T, certPath string) *x509.CertPool {
	t.Helper()
	content, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read test certificate: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(content) {
		t.Fatal("invalid test certificate")
	}
	return pool
}

func trojanRoundTrip(t *testing.T, server string, roots *x509.CertPool, password, target string, payload []byte) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := e2etrojan.Dial(ctx, server, "example.com", password, target, roots)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		_ = conn.Close()
		return nil, err
	}
	echo := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, echo); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if string(echo) != string(payload) {
		_ = conn.Close()
		return nil, fmt.Errorf("echo mismatch")
	}
	return conn, nil
}

func (e *stage1Env) waitForTrojan(t *testing.T, roots *x509.CertPool, secret, target string, payload []byte) net.Conn {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		conn, err := trojanRoundTrip(t, fmt.Sprintf("127.0.0.1:%d", e.business), roots, secret, target, payload)
		if err == nil {
			return conn
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("Trojan connection never succeeded: %v\nxray:\n%s\nnetdock:\n%s", last, tail(e.xrayLog), tail(e.netdockLog))
	return nil
}

func (e *stage1Env) expectTrojanRejected(t *testing.T, roots *x509.CertPool, secret, target string, payload []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := e2etrojan.Dial(ctx, fmt.Sprintf("127.0.0.1:%d", e.business), "example.com", secret, target, roots)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		return
	}
	echo := make([]byte, len(payload))
	n, err := io.ReadFull(conn, echo)
	if err == nil && n == len(payload) && string(echo) == string(payload) {
		t.Fatal("a revoked Trojan credential still received an echo response")
	}
}

// allowTestEchoTarget adds a narrowly scoped finalRules allow for the local
// echo backend to the initial test Xray configuration only. The production
// renderer stays unchanged; Xray v26 otherwise SSRF-blocks loopback targets.
// The rule matches only TCP to 127.0.0.1 on the echo port.
func allowTestEchoTarget(t *testing.T, runtimeConfig, echoAddr string) {
	t.Helper()
	_, portText, err := net.SplitHostPort(echoAddr)
	if err != nil {
		t.Fatalf("echo address: %v", err)
	}
	content, err := os.ReadFile(runtimeConfig)
	if err != nil {
		t.Fatalf("read runtime config: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(content, &parsed); err != nil {
		t.Fatalf("parse runtime config: %v", err)
	}
	outbounds, _ := parsed["outbounds"].([]any)
	if len(outbounds) == 0 {
		t.Fatal("runtime config has no outbound")
	}
	outbound, _ := outbounds[0].(map[string]any)
	outbound["settings"] = map[string]any{
		"finalRules": []any{map[string]any{
			"action": "allow", "network": "tcp", "ip": []string{"127.0.0.1"}, "port": portText,
		}},
	}
	encoded, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		t.Fatalf("encode runtime config: %v", err)
	}
	if err := os.WriteFile(runtimeConfig, append(encoded, '\n'), 0o600); err != nil {
		t.Fatalf("write runtime config: %v", err)
	}
}

// isTimeoutError reports whether err is a deadline or timeout. A timeout
// proves nothing about whether the peer closed the connection.
func isTimeoutError(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
}

// isTerminationError reports whether err is an explicit end of the
// connection: EOF, reset, broken pipe, or a locally closed connection.
func isTerminationError(err error) bool {
	for _, target := range []error{
		io.EOF, io.ErrUnexpectedEOF,
		syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE,
		os.ErrClosed, net.ErrClosed,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// expectConnectionTerminated requires explicit evidence that conn was
// dropped. A successful read or a timeout fails: both are compatible with a
// connection that is still usable.
func expectConnectionTerminated(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		if isTimeoutError(err) {
			t.Fatalf("old connection write timed out; a timeout is not proof of disconnection: %v", err)
		}
		if !isTerminationError(err) {
			t.Fatalf("old connection write failed without proof of termination: %v", err)
		}
		t.Logf("old connection write ended with an explicit termination error: %v", err)
		return
	}
	var buffer [64]byte
	_, err := conn.Read(buffer[:])
	switch {
	case err == nil:
		t.Fatal("the pre-restart connection still reads data after the whole-core restart")
	case isTimeoutError(err):
		t.Fatalf("old connection read timed out; a timeout is not proof of disconnection: %v", err)
	case isTerminationError(err):
		t.Logf("old connection terminated with an explicit error: %v", err)
	default:
		t.Fatalf("old connection read failed without proof of termination: %v", err)
	}
}

func (e *stage1Env) readXrayPID(t *testing.T) int {
	t.Helper()
	return readPID(t, filepath.Join(e.workdir, "xray.pid"))
}

func TestStage2TrojanUserLifecycle(t *testing.T) {
	e := newStage1Env(t)
	certPath, keyPath := writeStage1Certificate(t, e.workdir)
	e.seedDatabase(certPath, keyPath)
	echo := startEchoServer(t)
	runtimeConfig := e.writeRuntimeConfig(certPath, keyPath)
	allowTestEchoTarget(t, runtimeConfig, echo.addr)
	e.bootstrapAdmin()
	e.startNetDock(runtimeConfig)
	roots := e.certPool(t, certPath)
	if e.netdockIdentity == nil || e.xrayIdentity == nil {
		t.Fatal("the test processes were not registered with verified identities")
	}
	if code, body := e.waitForStatus("/health/live", http.StatusOK, 30*time.Second); code != http.StatusOK {
		t.Fatalf("live = %d %s\n%s", code, body, tail(e.netdockLog))
	}
	session := e.adminLogin(t)
	if code, body := e.waitForStatus("/health/ready", http.StatusOK, 60*time.Second); code != http.StatusOK {
		t.Fatalf("ready = %d %s\n%s", code, body, tail(e.netdockLog))
	}
	t.Logf("xray pid=%d start_ticks=%d http_port=%d business_port=%d echo=%s",
		e.xrayIdentity.PID, e.xrayIdentity.StartTicks, e.httpPort, e.business, echo.addr)

	// A. AddUser and a real Trojan+TLS connection.
	alice := e.createTrojanUser(t, session, "alice", "alice-trojan-secret", "stage2-alice")
	e.waitForUserState(t, session, "alice", "ACTIVE", "IN_SYNC", true)
	aliceConn := e.waitForTrojan(t, roots, "alice-trojan-secret", echo.addr, []byte("alice-connect"))
	t.Logf("Trojan TLS+auth+echo succeeded for alice (user %s)", alice.ID)

	// B. REJECT_NEW: the existing connection keeps working, new ones fail.
	e.revokeUser(t, session, alice.ID, "REJECT_NEW")
	e.waitForUserState(t, session, "alice", "REVOKED", "IN_SYNC", false)
	_ = aliceConn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := aliceConn.Write([]byte("alice-still-alive")); err != nil {
		t.Fatalf("existing REJECT_NEW connection write failed: %v", err)
	}
	echoBack := make([]byte, len("alice-still-alive"))
	if _, err := io.ReadFull(aliceConn, echoBack); err != nil || string(echoBack) != "alice-still-alive" {
		t.Fatalf("existing REJECT_NEW connection did not keep working: %v", err)
	}
	t.Log("REJECT_NEW: existing connection preserved data transfer")
	e.expectTrojanRejected(t, roots, "alice-trojan-secret", echo.addr, []byte("alice-new-connection"))
	t.Log("REJECT_NEW: new connection with the revoked credential rejected")
	_ = aliceConn.Close()

	// C. RESTART_CORE_DROP_ALL: old connection breaks, process identity
	// changes, and the revoked credential cannot reconnect.
	bob := e.createTrojanUser(t, session, "bob", "bob-trojan-secret", "stage2-bob")
	e.waitForUserState(t, session, "bob", "ACTIVE", "IN_SYNC", true)
	bobConn := e.waitForTrojan(t, roots, "bob-trojan-secret", echo.addr, []byte("bob-connect"))
	oldIdentity := e.xrayIdentity
	if oldIdentity == nil {
		t.Fatal("the initial Xray identity is missing")
	}
	e.revokeUser(t, session, bob.ID, "RESTART_CORE_DROP_ALL")

	var newIdentity *e2esupervisor.ProcessIdentity
	var registerErr error
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		pid := e.readXrayPID(t)
		if pid == oldIdentity.PID {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		newIdentity, registerErr = e.registry.Register(pid, e.workdir)
		if registerErr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if newIdentity == nil {
		t.Fatalf("no verified replacement Xray identity after RESTART_CORE_DROP_ALL: %v", registerErr)
	}
	// Identity is more than the PID: the restarted process must have a new
	// start time while still being the same pinned executable on the same
	// boot and in the same test workdir.
	if oldIdentity.PID == newIdentity.PID {
		t.Fatal("Xray PID did not change after RESTART_CORE_DROP_ALL")
	}
	if oldIdentity.SameProcess(newIdentity) {
		t.Fatal("Xray process identity did not change after RESTART_CORE_DROP_ALL")
	}
	if oldIdentity.StartTicks == newIdentity.StartTicks {
		t.Fatal("Xray start ticks did not change although the PID changed")
	}
	if oldIdentity.Exe != newIdentity.Exe {
		t.Fatalf("restarted Xray executable changed: %s -> %s", oldIdentity.Exe, newIdentity.Exe)
	}
	if oldIdentity.BootID != newIdentity.BootID {
		t.Fatalf("restarted Xray boot id changed: %s -> %s", oldIdentity.BootID, newIdentity.BootID)
	}
	if oldIdentity.Workdir != newIdentity.Workdir {
		t.Fatalf("restarted Xray workdir changed: %s -> %s", oldIdentity.Workdir, newIdentity.Workdir)
	}
	if oldIdentity.Alive() {
		t.Fatal("the pre-restart Xray identity is still alive after RESTART_CORE_DROP_ALL")
	}
	e.xrayPID = newIdentity.PID
	e.xrayIdentity = newIdentity
	t.Logf("RESTART_CORE_DROP_ALL: xray identity changed pid=%d ticks=%d -> pid=%d ticks=%d (exe=%s boot_id=%s workdir=%s)",
		oldIdentity.PID, oldIdentity.StartTicks, newIdentity.PID, newIdentity.StartTicks,
		newIdentity.Exe, newIdentity.BootID, newIdentity.Workdir)
	if code, body := e.waitForStatus("/health/ready", http.StatusOK, 60*time.Second); code != http.StatusOK {
		t.Fatalf("ready after drop-all = %d %s\n%s", code, body, tail(e.netdockLog))
	}
	e.waitForUserState(t, session, "bob", "REVOKED", "IN_SYNC", false)

	expectConnectionTerminated(t, bobConn, []byte("bob-after-restart"))
	_ = bobConn.Close()
	e.expectTrojanRejected(t, roots, "bob-trojan-secret", echo.addr, []byte("bob-new-connection"))
	t.Log("RESTART_CORE_DROP_ALL: revoked credential rejected on a new connection")

	runtime, err := os.ReadFile(filepath.Join(e.dataDir, "config", "runtime", "current.json"))
	if err != nil {
		t.Fatalf("read runtime config: %v", err)
	}
	if strings.Contains(string(runtime), "bob-trojan-secret") || strings.Contains(string(runtime), bob.Credentials[0].RuntimeKey) {
		t.Fatal("the runtime configuration still contains the revoked credential")
	}
	t.Log("runtime/current.json excludes the revoked bob credential")

	// Graceful shutdown of the real NetDock process and cleanup proof.
	used := e.stopNetDockGracefully(t, 30*time.Second)
	if used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock required %s; graceful SIGTERM did not terminate it", used)
	}
	time.Sleep(300 * time.Millisecond)
	if e.netdockIdentity.Alive() {
		t.Fatal("NetDock survived SIGTERM")
	}
	if e.xrayIdentity.Alive() {
		t.Fatal("the test Xray survived the NetDock shutdown")
	}
	if !portFree(10085) || !portFree(e.httpPort) || !portFree(e.business) {
		t.Fatal("a test port is still bound after shutdown")
	}
	t.Logf("graceful exit: netdock pid=%d gone (termination=%s); ports 10085/%d/%d released", e.netdockPID, used, e.httpPort, e.business)
}
