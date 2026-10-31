//go:build e2e

package cases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/deployment"
	e2esupervisor "netdock/tests/e2e/supervisor"
)

// stage4Env is the isolated real-process harness of the deployment and crash
// recovery acceptance. NetDock adopts an external Xray process so a NetDock
// stop or crash never kills the core, and the test can seed persisted
// recovery states while NetDock is stopped.
type stage4Env struct {
	*stage1Env
	certPath string
	keyPath  string
	session  stage2Session
}

func newStage4Env(t *testing.T) *stage4Env {
	t.Helper()
	e := newStage1Env(t)
	certPath, keyPath := writeStage1Certificate(t, e.workdir)
	e.seedDatabase(certPath, keyPath)
	runtimeConfig := e.writeRuntimeConfig(certPath, keyPath)
	e.bootstrapAdmin()
	supervisor := startExternalXray(t, e, runtimeConfig)
	t.Cleanup(e.cleanupProcesses)
	e.startNetDockAdoptingWithTLS(t, supervisor.PID(), runtimeConfig, certPath)
	e.waitForLiveAndReady(t)
	session := e.adminLogin(t)
	env := &stage4Env{
		stage1Env: e, certPath: certPath, keyPath: keyPath, session: session,
	}
	// A restart inside a deployment replaces Xray with a process this test
	// has not registered yet. On failure, clean it up through the same
	// identity verification as every other test signal.
	t.Cleanup(func() { env.terminateCurrentXrayFallback(t) })
	return env
}

// startNetDockAdoptingWithTLS is the Stage 4 variant of the Stage 3 adopt
// helper. The deployment canary needs a trust anchor and SNI on the NetDock
// process; the Stage 3 helper signature stays unchanged.
func (e *stage1Env) startNetDockAdoptingWithTLS(t *testing.T, xrayPID int, runtimeConfig, certPath string) {
	t.Helper()
	pidPath := filepath.Join(e.workdir, "netdock.pid")
	_ = os.Remove(pidPath)
	cmd := exec.Command(e.e2eBin)
	env := make([]string, 0, len(os.Environ())+12)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "NETDOCK_E2E_ADOPT_PID=") ||
			strings.HasPrefix(entry, "NETDOCK_E2E_KEEP_ADOPTED_CORE=") ||
			strings.HasPrefix(entry, "NETDOCK_E2E_TLS_CERT=") ||
			strings.HasPrefix(entry, "NETDOCK_E2E_TLS_SERVER_NAME=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"NETDOCK_CONFIG="+e.configPath,
		"NETDOCK_XRAY_BINARY="+e.binary,
		"NETDOCK_E2E_XRAY_CONFIG="+runtimeConfig,
		"NETDOCK_E2E_XRAY_LOG="+e.xrayLog,
		"NETDOCK_E2E_XRAY_PID_FILE="+filepath.Join(e.workdir, "xray.pid"),
		"NETDOCK_E2E_NETDOCK_PID_FILE="+pidPath,
		"NETDOCK_E2E_WORKDIR="+e.workdir,
		"NETDOCK_E2E_ADOPT_PID="+strconv.Itoa(xrayPID),
		"NETDOCK_E2E_KEEP_ADOPTED_CORE=1",
		"NETDOCK_E2E_TLS_CERT="+certPath,
		"NETDOCK_E2E_TLS_SERVER_NAME=example.com",
	)
	cmd.Env = env
	logFile, err := os.OpenFile(e.netdockLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open netdock log: %v", err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start netdock-e2e in TLS adopt mode: %v", err)
	}
	e.netdockCmd = cmd
	e.netdockPID = cmd.Process.Pid
	e.netdockDone = make(chan struct{})
	go func() {
		e.netdockWaitErr = cmd.Wait()
		close(e.netdockDone)
	}()
	t.Cleanup(func() { _ = logFile.Close() })
	identity, err := e.registry.Register(e.netdockPID, e.workdir)
	if err != nil {
		t.Fatalf("register adopted netdock: %v", err)
	}
	e.netdockIdentity = identity
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidPath); err == nil {
			got := readPID(t, pidPath)
			if got != e.netdockPID {
				t.Fatalf("netdock pid file = %d, process = %d", got, e.netdockPID)
			}
			return
		}
		select {
		case <-e.netdockDone:
			t.Fatalf("netdock exited before writing its pid file:\n%s", tail(e.netdockLog))
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for the TLS-adopted netdock pid file:\n%s", tail(e.netdockLog))
}

// apiDoLong uses a deployment-sized timeout: a real publish includes
// validation, a controlled restart and layered health checks.
func (e *stage4Env) apiDoLong(t *testing.T, method, path string, body []byte, session stage2Session, idempotencyKey string) (int, []byte) {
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
	response, err := (&http.Client{Timeout: 120 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, raw
}

// terminateCurrentXrayFallback is the last-resort cleanup for an Xray that
// was restarted by a deployment but never refreshed by the test. The PID file
// is never trusted alone: Register only succeeds when the process executable,
// boot id, start ticks, argument vector and work directory are all proven.
func (e *stage4Env) terminateCurrentXrayFallback(t *testing.T) {
	content, err := os.ReadFile(filepath.Join(e.workdir, "xray.pid"))
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil || pid <= 0 {
		return
	}
	if _, err := e.registry.Register(pid, e.workdir); err != nil {
		return
	}
	used, err := e.registry.Terminate(pid, 5*time.Second)
	if err != nil {
		t.Logf("cleanup fallback: xray pid %d termination failed: %v", pid, err)
		return
	}
	t.Logf("cleanup fallback: xray pid %d termination=%s", pid, used)
}

type stage4DeploymentDTO struct {
	ID                  string `json:"id"`
	NodeID              string `json:"node_id"`
	CandidateRevisionID string `json:"candidate_revision_id"`
	PreviousRevisionID  string `json:"previous_revision_id"`
	State               string `json:"state"`
	ErrorCode           string `json:"error_code"`
	FencingToken        int64  `json:"fencing_token"`
}

func parseDeployment(t *testing.T, raw []byte) stage4DeploymentDTO {
	t.Helper()
	var dep stage4DeploymentDTO
	if err := json.Unmarshal(raw, &dep); err != nil {
		t.Fatalf("parse deployment: %v (%s)", err, raw)
	}
	return dep
}

func (e *stage4Env) publish(t *testing.T) (int, []byte) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"node_id": "node-1"})
	return e.apiDoLong(t, http.MethodPost, "/api/v1/config/deploy", body, e.session, "")
}

// refreshXrayIdentity waits for the supervised Xray process to be replaced
// and registers the new full identity. It refuses a PID reuse that does not
// match the pinned executable, boot and work directory.
func (e *stage4Env) refreshXrayIdentity(t *testing.T, previous *e2esupervisor.ProcessIdentity) *e2esupervisor.ProcessIdentity {
	t.Helper()
	if previous == nil {
		t.Fatal("no previous Xray identity")
	}
	deadline := time.Now().Add(30 * time.Second)
	var identity *e2esupervisor.ProcessIdentity
	var lastErr error
	for time.Now().Before(deadline) {
		pid := readPID(t, filepath.Join(e.workdir, "xray.pid"))
		if pid != previous.PID {
			identity, lastErr = e.registry.Register(pid, e.workdir)
			if lastErr == nil {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if identity == nil {
		t.Fatalf("no verified replacement Xray identity: %v\nnetdock:\n%s\nxray:\n%s", lastErr, tail(e.netdockLog), tail(e.xrayLog))
	}
	if identity.SameProcess(previous) || identity.StartTicks == previous.StartTicks {
		t.Fatalf("Xray identity did not change: %+v -> %+v", previous, identity)
	}
	if identity.Exe != previous.Exe || identity.BootID != previous.BootID || identity.Workdir != previous.Workdir {
		t.Fatalf("Xray restart changed pinned identity fields: %+v -> %+v", previous, identity)
	}
	if previous.Alive() {
		t.Fatal("the previous Xray identity is still alive after the restart")
	}
	e.xrayPID = identity.PID
	e.xrayIdentity = identity
	waitForTCP(t, "127.0.0.1:10085", 15*time.Second)
	waitForTCP(t, "127.0.0.1:"+strconv.Itoa(e.business), 15*time.Second)
	return identity
}

func (e *stage4Env) assertXrayUnchanged(t *testing.T) {
	t.Helper()
	if !e.xrayIdentity.MatchesCurrent() {
		t.Fatal("the Xray process changed when no restart was expected")
	}
	if got := readPID(t, filepath.Join(e.workdir, "xray.pid")); got != e.xrayPID {
		t.Fatalf("xray pid file = %d, want the unchanged pid %d", got, e.xrayPID)
	}
}

func (e *stage4Env) runtimeCurrentHash(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(e.dataDir, "config", "runtime", "current.json"))
	if err != nil {
		t.Fatalf("read runtime current: %v", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (e *stage4Env) waitForDeploymentState(t *testing.T, nodeID, want string, timeout time.Duration) []stage4DeploymentDTO {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []stage4DeploymentDTO
	for time.Now().Before(deadline) {
		code, raw := e.apiDo(t, http.MethodGet, "/api/v1/deployments?node_id="+nodeID, nil, e.session, "")
		if code != http.StatusOK {
			t.Fatalf("list deployments = %d %s", code, raw)
		}
		var parsed struct {
			Deployments []stage4DeploymentDTO `json:"deployments"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("parse deployments: %v", err)
		}
		last = parsed.Deployments
		if len(last) > 0 && last[0].State == want {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("latest deployment did not reach %s: %+v", want, last)
	return last
}

func (e *stage4Env) dbPath() string { return filepath.Join(e.dataDir, "netdock.db") }

func openStage4Writable(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: path, MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("open writable db: %v", err)
	}
	return db
}

func stage4TLSJSON(t *testing.T, certPath, keyPath string) string {
	t.Helper()
	return stage4TLSJSONALPN(t, certPath, keyPath, []string{"h2", "http/1.1"})
}

func stage4TLSJSONALPN(t *testing.T, certPath, keyPath string, alpn []string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"enabled": true, "serverName": "example.com",
		"certificateFile": certPath, "keyFile": keyPath,
		"alpn": alpn,
	})
	if err != nil {
		t.Fatalf("encode tls json: %v", err)
	}
	return string(encoded)
}

func stage4BumpGeneration(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`UPDATE nodes SET desired_generation = desired_generation + 1 WHERE id = 'node-1'`); err != nil {
		t.Fatalf("bump generation: %v", err)
	}
}

func (e *stage4Env) setInboundTLS(t *testing.T, raw string) {
	t.Helper()
	db := openStage4Writable(t, e.dbPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE inbounds SET tls_json = ? WHERE id = 'ib-1'`, raw); err != nil {
		t.Fatalf("update tls_json: %v", err)
	}
	stage4BumpGeneration(t, db)
}

func (e *stage4Env) setInboundListen(t *testing.T, address string) {
	t.Helper()
	db := openStage4Writable(t, e.dbPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE inbounds SET listen_address = ? WHERE id = 'ib-1'`, address); err != nil {
		t.Fatalf("update listen_address: %v", err)
	}
	stage4BumpGeneration(t, db)
}

func stage4Scalar(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

type stage4CheckKey struct {
	Phase string
	Type  string
}

// persistedDeployment reads the terminal state and error code from the
// database. The publish response DTO mirrors the in-memory state but does not
// carry the terminal error code.
func (e *stage4Env) persistedDeployment(t *testing.T, deploymentID string) (string, string) {
	t.Helper()
	db := openStage3DB(t, e.dbPath())
	var state string
	var code sql.NullString
	if err := db.QueryRow(`SELECT state, error_code FROM deployments WHERE id = ?`, deploymentID).
		Scan(&state, &code); err != nil {
		t.Fatalf("read deployment %s: %v", deploymentID, err)
	}
	return state, code.String
}

func (e *stage4Env) deploymentChecks(t *testing.T, deploymentID string) map[stage4CheckKey]string {
	t.Helper()
	db := openStage3DB(t, e.dbPath())
	rows, err := db.Query(`SELECT phase, check_type, status FROM deployment_checks
		WHERE deployment_id = ? ORDER BY created_at_ms, id`, deploymentID)
	if err != nil {
		t.Fatalf("query deployment checks: %v", err)
	}
	defer rows.Close()
	checks := map[stage4CheckKey]string{}
	for rows.Next() {
		var phase, checkType, status string
		if err := rows.Scan(&phase, &checkType, &status); err != nil {
			t.Fatalf("scan deployment check: %v", err)
		}
		checks[stage4CheckKey{Phase: phase, Type: checkType}] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("deployment checks: %v", err)
	}
	return checks
}

func (e *stage4Env) waitForRuntimeHash(t *testing.T, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		last = e.runtimeCurrentHash(t)
		if last == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("runtime hash did not return to %s; last=%s", want, last)
}

type stage4RevisionRow struct {
	ID            string
	State         string
	ContentPath   string
	ContentSHA256 string
}

func (e *stage4Env) activeRelease(t *testing.T) stage4RevisionRow {
	t.Helper()
	db := openStage3DB(t, e.dbPath())
	var revision stage4RevisionRow
	err := db.QueryRow(`
		SELECT r.id, r.state, r.content_path, r.content_sha256
		FROM nodes n JOIN config_revisions r ON r.id = n.active_revision_id
		WHERE n.id = 'node-1'`).Scan(&revision.ID, &revision.State, &revision.ContentPath, &revision.ContentSHA256)
	if err != nil {
		t.Fatalf("read active release: %v", err)
	}
	return revision
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func TestStage4DeploymentRollbackAndDegraded(t *testing.T) {
	e := newStage4Env(t)
	t.Logf("netdock pid=%d xray pid=%d http=%d business=%d", e.netdockPID, e.xrayPID, e.httpPort, e.business)

	// A desired user exists before the baseline so every release, rollback
	// and recovery carries it.
	user := e.createTrojanUser(t, e.session, "alice", "stage4-alice-secret", "stage4-alice")
	e.waitForUserState(t, e.session, "alice", "ACTIVE", "IN_SYNC", true)
	if len(user.Credentials) == 0 {
		t.Fatal("alice has no credential")
	}

	// A. Baseline successful publish of the unchanged desired state.
	previous := *e.xrayIdentity
	code, raw := e.publish(t)
	if code != http.StatusOK {
		t.Fatalf("baseline publish = %d %s\nnetdock:\n%s\nxray:\n%s", code, raw, tail(e.netdockLog), tail(e.xrayLog))
	}
	baseline := parseDeployment(t, raw)
	if baseline.State != "ACTIVE" {
		t.Fatalf("baseline deployment = %s/%s, want ACTIVE", baseline.State, baseline.ErrorCode)
	}
	e.refreshXrayIdentity(t, &previous)
	baselineRevision := e.activeRelease(t)
	if baselineRevision.ID != baseline.CandidateRevisionID {
		t.Fatalf("node active revision = %s, want baseline candidate %s", baselineRevision.ID, baseline.CandidateRevisionID)
	}
	baselineRuntime := e.runtimeCurrentHash(t)
	if baselineRuntime != baselineRevision.ContentSHA256 {
		t.Fatalf("runtime hash %s != baseline revision hash %s", baselineRuntime, baselineRevision.ContentSHA256)
	}
	t.Logf("baseline deployment %s ACTIVE; revision=%s runtime=%s", baseline.ID, baselineRevision.ID, baselineRuntime)

	// B. Request validation never creates a deployment.
	db := openStage3DB(t, e.dbPath())
	deploymentsBefore := stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments`)
	body, _ := json.Marshal(map[string]any{"node_id": "node-1"})
	if code, raw := e.apiDo(t, http.MethodPost, "/api/v1/config/deploy", body, stage2Session{}, ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated deploy = %d %s, want 401", code, raw)
	}
	noCSRF := e.session
	noCSRF.csrf = ""
	if code, raw := e.apiDo(t, http.MethodPost, "/api/v1/config/deploy", body, noCSRF, ""); code != http.StatusForbidden {
		t.Fatalf("deploy without CSRF = %d %s, want 403", code, raw)
	}
	if code, raw := e.apiDo(t, http.MethodPost, "/api/v1/config/deploy", []byte("{"), e.session, ""); code != http.StatusBadRequest {
		t.Fatalf("malformed deploy body = %d %s, want 400", code, raw)
	}
	if code, raw := e.apiDo(t, http.MethodPost, "/api/v1/config/deploy",
		[]byte(`{"node_id":"node-1","unit":"xray"}`), e.session, ""); code != http.StatusBadRequest {
		t.Fatalf("unknown deploy field = %d %s, want 400", code, raw)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments`); got != deploymentsBefore {
		t.Fatalf("validation failures created a deployment: %d -> %d", deploymentsBefore, got)
	}
	t.Log("auth=401 CSRF=403 malformed=400 unknown-field=400; no deployment created")

	// C. Invalid tls_json is a request error and creates no deployment.
	e.setInboundTLS(t, `{"enabled":`)
	if code, raw := e.publish(t); code != http.StatusBadRequest {
		t.Fatalf("publish with invalid tls_json = %d %s, want 400", code, raw)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments`); got != deploymentsBefore {
		t.Fatalf("invalid tls_json created a deployment: %d -> %d", deploymentsBefore, got)
	}
	e.setInboundTLS(t, stage4TLSJSON(t, e.certPath, e.keyPath))
	t.Log("invalid tls_json: 400 INVALID_ARGUMENT, no deployment")

	// D. An unreadable certificate path fails validation before any restart.
	garbageCert := filepath.Join(e.workdir, "garbage-cert.pem")
	if err := os.Mkdir(garbageCert, 0o700); err != nil {
		t.Fatalf("create garbage certificate path: %v", err)
	}
	e.setInboundTLS(t, stage4TLSJSON(t, garbageCert, e.keyPath))
	runtimeBeforeGarbage := e.runtimeCurrentHash(t)
	if code, raw := e.publish(t); code != http.StatusConflict {
		t.Fatalf("publish with garbage certificate = %d %s, want 409", code, raw)
	} else {
		rejected := parseDeployment(t, raw)
		state, code := e.persistedDeployment(t, rejected.ID)
		if rejected.State != "REJECTED" || rejected.ErrorCode != "VALIDATION_FAILED" || state != "REJECTED" || code != "VALIDATION_FAILED" {
			t.Fatalf("garbage certificate deployment = %s/%s, want REJECTED/VALIDATION_FAILED", state, code)
		}
		e.assertXrayUnchanged(t)
		if e.runtimeCurrentHash(t) != runtimeBeforeGarbage {
			t.Fatal("validation failure changed the runtime file")
		}
		t.Logf("garbage certificate path: %s REJECTED/VALIDATION_FAILED, no restart", rejected.ID)
	}
	e.setInboundTLS(t, stage4TLSJSON(t, e.certPath, e.keyPath))

	// E. Bind failure: the candidate cannot start, the previous release is
	// restored and verified.
	e.setInboundListen(t, "192.0.2.1")
	previous = *e.xrayIdentity
	code, raw = e.publish(t)
	if code != http.StatusConflict {
		t.Fatalf("bind-failure publish = %d %s, want 409\n%s", code, raw, tail(e.netdockLog))
	}
	bindFailure := parseDeployment(t, raw)
	bindState, bindCode := e.persistedDeployment(t, bindFailure.ID)
	checks := e.deploymentChecks(t, bindFailure.ID)
	if bindFailure.ErrorCode != "HEALTH_FAILED" || bindState != "ROLLED_BACK" || bindCode != "HEALTH_FAILED" {
		t.Fatalf("bind failure deployment = %s/%s, want ROLLED_BACK/HEALTH_FAILED; checks=%+v\nnetdock:\n%s\nxray:\n%s",
			bindState, bindCode, checks, tail(e.netdockLog), tail(e.xrayLog))
	}
	e.refreshXrayIdentity(t, &previous)
	if checks[stage4CheckKey{Phase: "ACTIVE", Type: "listeners"}] != "FAIL" &&
		checks[stage4CheckKey{Phase: "ACTIVE", Type: "process"}] != "FAIL" {
		t.Fatalf("bind failure ACTIVE checks did not record the failed listener: %+v", checks)
	}
	if checks[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}] != "PASS" {
		t.Fatalf("bind failure ROLLBACK process check = %q, want PASS", checks[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}])
	}
	e.setInboundListen(t, "127.0.0.1")
	e.waitForRuntimeHash(t, baselineRuntime, 40*time.Second)
	if active := e.activeRelease(t); active.ID != baselineRevision.ID {
		t.Fatalf("bind rollback active revision = %s, want %s", active.ID, baselineRevision.ID)
	}
	t.Logf("bind failure: %s ROLLED_BACK/HEALTH_FAILED; baseline revision and runtime restored", bindFailure.ID)

	// F. Canary failure: the core starts with an untrusted certificate, but
	// the protocol canary rejects it and the previous release is restored.
	untrustedDir := filepath.Join(e.workdir, "untrusted")
	if err := os.Mkdir(untrustedDir, 0o700); err != nil {
		t.Fatalf("mkdir untrusted: %v", err)
	}
	untrustedCert, untrustedKey := writeStage1Certificate(t, untrustedDir)
	e.setInboundTLS(t, stage4TLSJSON(t, untrustedCert, untrustedKey))
	previous = *e.xrayIdentity
	code, raw = e.publish(t)
	if code != http.StatusConflict {
		t.Fatalf("canary-failure publish = %d %s, want 409\n%s", code, raw, tail(e.netdockLog))
	}
	canaryFailure := parseDeployment(t, raw)
	canaryState, canaryCode := e.persistedDeployment(t, canaryFailure.ID)
	if canaryFailure.ErrorCode != "HEALTH_FAILED" || canaryState != "ROLLED_BACK" || canaryCode != "HEALTH_FAILED" {
		t.Fatalf("canary failure deployment = %s/%s, want ROLLED_BACK/HEALTH_FAILED", canaryState, canaryCode)
	}
	e.refreshXrayIdentity(t, &previous)
	checks = e.deploymentChecks(t, canaryFailure.ID)
	if checks[stage4CheckKey{Phase: "ACTIVE", Type: "canary"}] != "FAIL" {
		t.Fatalf("canary failure ACTIVE canary check = %q, want FAIL; checks=%+v", checks[stage4CheckKey{Phase: "ACTIVE", Type: "canary"}], checks)
	}
	if checks[stage4CheckKey{Phase: "ROLLBACK", Type: "canary"}] != "PASS" {
		t.Fatalf("canary failure ROLLBACK canary check = %q, want PASS", checks[stage4CheckKey{Phase: "ROLLBACK", Type: "canary"}])
	}
	e.setInboundTLS(t, stage4TLSJSON(t, e.certPath, e.keyPath))
	e.waitForRuntimeHash(t, baselineRuntime, 40*time.Second)
	t.Logf("canary failure: %s ROLLED_BACK with the canary layer FAIL", canaryFailure.ID)

	// G. Rollback failure: corrupt the previous revision archive, publish a
	// candidate that fails health, and require DEGRADED without overwriting
	// the unverified file.
	corrupted := []byte("corrupted previous revision\n")
	if err := os.WriteFile(baselineRevision.ContentPath, corrupted, 0o600); err != nil {
		t.Fatalf("corrupt previous revision: %v", err)
	}
	e.setInboundTLS(t, stage4TLSJSON(t, untrustedCert, untrustedKey))
	previous = *e.xrayIdentity
	code, raw = e.publish(t)
	if code != http.StatusConflict {
		t.Fatalf("rollback-failure publish = %d %s, want 409\n%s", code, raw, tail(e.netdockLog))
	}
	degraded := parseDeployment(t, raw)
	degradedState, degradedCode := e.persistedDeployment(t, degraded.ID)
	if degraded.ErrorCode != "ROLLBACK_REVISION_UNVERIFIED" || degradedState != "DEGRADED" {
		t.Fatalf("rollback failure deployment = %s/%s, want DEGRADED", degradedState, degradedCode)
	}
	if degradedCode != "ROLLBACK_REVISION_UNVERIFIED" {
		t.Fatalf("rollback failure code = %s, want ROLLBACK_REVISION_UNVERIFIED", degradedCode)
	}
	e.refreshXrayIdentity(t, &previous)
	corruptedAfter, err := os.ReadFile(baselineRevision.ContentPath)
	if err != nil {
		t.Fatalf("read corrupted revision: %v", err)
	}
	if !bytes.Equal(corruptedAfter, corrupted) {
		t.Fatal("the rollback overwrote an unverified revision file")
	}
	runtimeAfterDegrade := e.runtimeCurrentHash(t)
	if runtimeAfterDegrade == sha256HexBytes(corrupted) {
		t.Fatal("the runtime file carries the corrupted previous revision")
	}
	if runtimeAfterDegrade == baselineRuntime {
		t.Fatal("the runtime file was rolled back although the previous revision was unverified")
	}
	t.Logf("rollback failure: %s DEGRADED/%s; corrupted previous file untouched", degraded.ID, degradedCode)

	// H. DEGRADED blocks mutations but not read-only diagnostics.
	generationBefore := stage4Scalar(t, db, `SELECT desired_generation FROM nodes WHERE id = 'node-1'`)
	deploymentsBefore = stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments`)
	operationsBefore := stage4Scalar(t, db, `SELECT COUNT(*) FROM runtime_user_operations`)
	usersBefore := stage4Scalar(t, db, `SELECT COUNT(*) FROM users`)
	blockedCode, blockedRaw := e.publish(t)
	if blockedCode != http.StatusConflict || !bytes.Contains(blockedRaw, []byte(`"code":"DEGRADED"`)) {
		t.Fatalf("blocked publish = %d %s, want 409 DEGRADED", blockedCode, blockedRaw)
	}
	createBody, _ := json.Marshal(map[string]any{
		"node_id": "node-1", "inbound_id": "ib-1", "display_name": "blocked",
		"protocol": "TROJAN", "secret": "blocked-secret",
	})
	if code, raw := e.apiDo(t, http.MethodPost, "/api/v1/users", createBody, e.session, "blocked-create"); code != http.StatusConflict ||
		!bytes.Contains(raw, []byte(`"code":"DEGRADED"`)) {
		t.Fatalf("blocked create = %d %s, want 409 DEGRADED", code, raw)
	}
	for _, action := range []struct {
		name string
		body []byte
	}{
		{"suspend", nil},
		{"resume", nil},
		{"revoke", []byte(`{"mode":"REJECT_NEW"}`)},
		{"rotate", []byte(`{"secret":"blocked-rotate"}`)},
	} {
		code, raw := e.apiDo(t, http.MethodPost, "/api/v1/users/"+user.ID+"/"+action.name, action.body, e.session, "")
		if code != http.StatusConflict || !bytes.Contains(raw, []byte(`"code":"DEGRADED"`)) {
			t.Fatalf("blocked %s = %d %s, want 409 DEGRADED", action.name, code, raw)
		}
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments`); got != deploymentsBefore {
		t.Fatalf("a blocked publish created a deployment: %d -> %d", deploymentsBefore, got)
	}
	if got := stage4Scalar(t, db, `SELECT desired_generation FROM nodes WHERE id = 'node-1'`); got != generationBefore {
		t.Fatalf("blocked mutations changed the generation: %d -> %d", generationBefore, got)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM runtime_user_operations`); got != operationsBefore {
		t.Fatalf("blocked mutations queued operations: %d -> %d", operationsBefore, got)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM users`); got != usersBefore {
		t.Fatalf("blocked create added a user: %d -> %d", usersBefore, got)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM users WHERE id = ?`, user.ID).Scan(&status); err != nil {
		t.Fatalf("read user status: %v", err)
	}
	if status != "ACTIVE" {
		t.Fatalf("blocked mutations changed the user status to %s", status)
	}
	t.Log("DEGRADED: publish and create/suspend/resume/revoke/rotate all returned 409; no state changed")

	for _, read := range []struct {
		path string
		want string
	}{
		{"/api/v1/users?node_id=node-1", `"users"`},
		{"/api/v1/deployments?node_id=node-1", `"DEGRADED"`},
		{"/api/v1/config/revisions?node_id=node-1", `"revisions"`},
		{"/api/v1/runtime?node_id=node-1", `"epochs"`},
		{"/api/v1/inbounds", `"inbounds"`},
	} {
		code, raw := e.apiDo(t, http.MethodGet, read.path, nil, e.session, "")
		if code != http.StatusOK || !bytes.Contains(raw, []byte(read.want)) {
			t.Fatalf("read-only %s = %d %s", read.path, code, raw)
		}
	}
	if code, raw := e.get("/health/live", ""); code != http.StatusOK {
		t.Fatalf("live while DEGRADED = %d %s", code, raw)
	}
	t.Log("read-only endpoints and /health/live remain available while DEGRADED")

	// I. A NetDock restart must not overwrite the unknown runtime content.
	runtimeBeforeRestart := e.runtimeCurrentHash(t)
	if used := e.stopNetDockGracefully(t, 30*time.Second); used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock shutdown while DEGRADED used %s", used)
	}
	if !e.xrayIdentity.Alive() {
		t.Fatal("the adopted Xray died with NetDock")
	}
	e.startNetDockAdoptingWithTLS(t, e.xrayPID, filepath.Join(e.dataDir, "config", "runtime", "current.json"), e.certPath)
	if code, raw := e.waitForStatus("/health/live", http.StatusOK, 30*time.Second); code != http.StatusOK {
		t.Fatalf("live after DEGRADED restart = %d %s\n%s", code, raw, tail(e.netdockLog))
	}
	e.session = e.adminLogin(t)
	time.Sleep(2 * time.Second)
	if got := e.runtimeCurrentHash(t); got != runtimeBeforeRestart {
		t.Fatalf("startup overwrote the DEGRADED runtime file: %s -> %s", runtimeBeforeRestart, got)
	}
	latest := e.waitForDeploymentState(t, "node-1", "DEGRADED", 10*time.Second)
	if latest[0].ID != degraded.ID {
		t.Fatalf("latest deployment after restart = %s, want %s", latest[0].ID, degraded.ID)
	}
	if code, raw := e.get("/health/ready", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("readiness while DEGRADED = %d %s, want 503", code, raw)
	}
	if code, raw := e.apiDo(t, http.MethodGet, "/api/v1/users?node_id=node-1", nil, e.session, ""); code != http.StatusOK {
		t.Fatalf("read-only users after DEGRADED restart = %d %s", code, raw)
	}
	t.Log("restart while DEGRADED: runtime hash unchanged, readiness 503, read-only API available")

	// J. Consistency: one ACTIVE release revision, node pointer == runtime,
	// and no deployment that claims an effective ACTIVE candidate while the
	// node is DEGRADED.
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM config_revisions
		WHERE node_id = 'node-1' AND kind = 'RELEASE' AND state = 'ACTIVE'`); got != 1 {
		t.Fatalf("ACTIVE RELEASE revisions = %d, want 1", got)
	}
	active := e.activeRelease(t)
	if active.ID != degraded.CandidateRevisionID {
		t.Fatalf("node active revision = %s, want the DEGRADED candidate %s", active.ID, degraded.CandidateRevisionID)
	}
	if e.runtimeCurrentHash(t) != active.ContentSHA256 {
		t.Fatalf("runtime hash does not match the node active revision %s", active.ID)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM deployments d
		JOIN config_revisions r ON r.id = d.candidate_revision_id
		WHERE d.node_id = 'node-1' AND d.state = 'ACTIVE' AND r.state = 'ACTIVE'`); got != 0 {
		t.Fatalf("%d deployment(s) claim an effective ACTIVE revision while the node is DEGRADED", got)
	}
	if got := stage4Scalar(t, db, `SELECT COUNT(*) FROM audit_logs
		WHERE action = 'deployment.degraded' AND resource_id = ?`, degraded.ID); got == 0 {
		t.Fatal("the DEGRADED transition left no audit record")
	}
	t.Logf("consistency: one ACTIVE revision (%s) equals the node pointer/runtime; no false ACTIVE claim", active.ID)

	// Cleanup proof.
	if used := e.stopNetDockGracefully(t, 30*time.Second); used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("final NetDock shutdown used %s", used)
	}
	termination, err := e.registry.Terminate(e.xrayPID, 10*time.Second)
	if err != nil {
		t.Fatalf("terminate test Xray: %v", err)
	}
	if e.netdockIdentity.Alive() || e.xrayIdentity.Alive() {
		t.Fatal("a test process survived cleanup")
	}
	if !portFree(10085) || !portFree(e.httpPort) || !portFree(e.business) {
		t.Fatal("a test port is still bound after cleanup")
	}
	t.Logf("cleanup: netdock=SIGTERM xray=%s; ports released", termination)
}

func sha256HexBytes(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// --- Crash recovery seeding -------------------------------------------------

// stage4Variant returns the desired listener and ALPN of a candidate. The
// baseline desired state is ALPN ["h2","http/1.1"] on 127.0.0.1; every
// variant differs from it and from its predecessor, so a hash match against
// the candidate or the previous revision is unambiguous.
func stage4Variant(variant int) (string, []string) {
	alpnOptions := [][]string{
		{"http/1.1"},
		{"h2"},
		{"h2", "http/1.1"},
		{"http/1.1"},
		{"h2"},
	}
	listen := "127.0.0.1"
	if variant >= 2 {
		listen = "0.0.0.0"
	}
	return listen, alpnOptions[variant%len(alpnOptions)]
}

// stage4RenderCandidate renders a valid release candidate without users or
// test-only routing.
func stage4RenderCandidate(t *testing.T, e *stage4Env, variant int) []byte {
	t.Helper()
	listen, alpn := stage4Variant(variant)
	inbound := core.DesiredInbound{
		Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: listen, Port: uint32(e.business), Enabled: true,
		TLS: core.TLSConfig{
			Enabled: true, ServerName: "example.com",
			CertificatePath: e.certPath, KeyPath: e.keyPath,
			ALPN: alpn,
		},
	}
	rendered, err := xray.NewRenderer().Render(core.DesiredConfig{Inbounds: []core.DesiredInbound{inbound}})
	if err != nil {
		t.Fatalf("render candidate: %v", err)
	}
	return rendered.Content
}

func stage4ActivePath(e *stage4Env) string {
	return filepath.Join(e.dataDir, "config", "active", "node-1.json")
}

func writeStage4Atomic(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	temp := path + ".tmp-" + ulid.Make().String()
	if err := os.WriteFile(temp, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", temp, err)
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		t.Fatalf("rename %s: %v", path, err)
	}
}

// stage4Seeder uses the production Store and Repository APIs to create a
// persisted deployment state while NetDock is stopped, exactly as a crash at
// that boundary would leave it.
type stage4Seeder struct {
	t          *testing.T
	e          *stage4Env
	db         *sql.DB
	store      *config.Store
	repo       *deployment.Repository
	coord      *coordination.Coordinator
	lease      *coordination.Lease
	generation int64
	previous   *config.Revision
}

func newStage4Seeder(t *testing.T, e *stage4Env) *stage4Seeder {
	t.Helper()
	db := openStage4Writable(t, e.dbPath())
	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(e.dataDir, "config")})
	if err != nil {
		_ = db.Close()
		t.Fatalf("config.NewStore: %v", err)
	}
	coord := coordination.NewCoordinator(db)
	lease, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment,
		"seed-"+ulid.Make().String(), 5*time.Minute)
	if err != nil {
		_ = db.Close()
		t.Fatalf("acquire seed lease: %v", err)
	}
	if _, err := db.Exec(`UPDATE nodes SET desired_generation = desired_generation + 1 WHERE id = 'node-1'`); err != nil {
		_ = lease.Release(context.Background())
		_ = db.Close()
		t.Fatalf("bump generation: %v", err)
	}
	seeder := &stage4Seeder{t: t, e: e, db: db, store: store,
		repo: deployment.NewRepository(db), coord: coord, lease: lease}
	if err := db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&seeder.generation); err != nil {
		seeder.close()
		t.Fatalf("read generation: %v", err)
	}
	var activeID sql.NullString
	if err := db.QueryRow(`SELECT active_revision_id FROM nodes WHERE id = 'node-1'`).Scan(&activeID); err != nil {
		seeder.close()
		t.Fatalf("read active revision: %v", err)
	}
	if activeID.Valid && activeID.String != "" {
		seeder.previous, err = store.FindRevision(context.Background(), activeID.String)
		if err != nil {
			seeder.close()
			t.Fatalf("find previous revision: %v", err)
		}
	}
	return seeder
}

func (s *stage4Seeder) close() {
	if s.lease != nil {
		_ = s.lease.Release(context.Background())
	}
	if s.db != nil {
		_ = s.db.Close()
	}
}

func (s *stage4Seeder) candidate(variant int) (*config.PreparedRevision, *config.Revision) {
	s.t.Helper()
	// The release is rendered from the desired state, as in production.
	// Update the inbound to the variant before rendering so recovery
	// reconciliation and the startup checkpoint produce the same bytes.
	listen, alpn := stage4Variant(variant)
	if _, err := s.db.Exec(`UPDATE inbounds SET listen_address = ?, tls_json = ? WHERE id = 'ib-1'`,
		listen, stage4TLSJSONALPN(s.t, s.e.certPath, s.e.keyPath, alpn)); err != nil {
		s.t.Fatalf("update desired inbound: %v", err)
	}
	content := stage4RenderCandidate(s.t, s.e, variant)
	prepared, err := s.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: s.generation, Kind: config.KindRelease, Content: content,
	})
	if err != nil {
		s.t.Fatalf("prepare candidate: %v", err)
	}
	revision, err := s.store.InsertPreparedRevision(context.Background(), s.lease, prepared, config.StateValidated)
	if err != nil {
		s.t.Fatalf("insert prepared revision: %v", err)
	}
	return prepared, revision
}

func (s *stage4Seeder) createDeployment(candidate *config.Revision, target deployment.State) *deployment.Deployment {
	s.t.Helper()
	dep := &deployment.Deployment{
		ID: ulid.Make().String(), NodeID: "node-1", CandidateRevisionID: candidate.ID,
		State: deployment.StateValidating,
	}
	if s.previous != nil {
		dep.PreviousRevisionID = s.previous.ID
	}
	if err := s.repo.Create(context.Background(), s.lease, dep, s.generation); err != nil {
		s.t.Fatalf("create deployment: %v", err)
	}
	if target == deployment.StateValidating {
		return dep
	}
	steps := []deployment.State{
		deployment.StateReady, deployment.StateApplying,
		deployment.StateVerifying, deployment.StateRollingBack,
	}
	for _, next := range steps {
		if err := s.repo.Transition(context.Background(), s.lease, dep.ID, dep.State, next,
			s.generation, "", ""); err != nil {
			s.t.Fatalf("transition %s -> %s: %v", dep.State, next, err)
		}
		dep.State = next
		if next == target {
			return dep
		}
	}
	s.t.Fatalf("unsupported seed target %s", target)
	return nil
}

// restorePreviousFiles recreates the on-disk state right after a successful
// activation of the current active revision. A previous startup checkpoint
// may have advanced only the runtime file, so a crash-state seed explicitly
// restores both files from the verified previous revision.
func (s *stage4Seeder) restorePreviousFiles() {
	s.t.Helper()
	if s.previous == nil {
		s.t.Fatal("no previous revision to restore")
	}
	content, err := os.ReadFile(s.previous.ContentPath)
	if err != nil {
		s.t.Fatalf("read previous revision: %v", err)
	}
	writeStage4Atomic(s.t, s.store.ActivePath("node-1"), content)
	writeStage4Atomic(s.t, s.store.CurrentRuntimePath(), content)
	writeStage4Atomic(s.t, s.store.RuntimePath("node-1"), content)
}

func (s *stage4Seeder) activate(prepared *config.PreparedRevision, revision *config.Revision) {
	s.t.Helper()
	if _, _, err := s.store.ActivatePreparedRevision(context.Background(), s.lease, revision.ID, prepared); err != nil {
		s.t.Fatalf("activate prepared revision: %v", err)
	}
}

func (s *stage4Seeder) publishFiles(prepared *config.PreparedRevision) {
	s.t.Helper()
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		s.t.Fatalf("publish candidate file: %v", err)
	}
	content, err := os.ReadFile(prepared.FinalPath)
	if err != nil {
		s.t.Fatalf("read published candidate: %v", err)
	}
	writeStage4Atomic(s.t, s.store.ActivePath("node-1"), content)
	writeStage4Atomic(s.t, s.store.CurrentRuntimePath(), content)
	writeStage4Atomic(s.t, s.store.RuntimePath("node-1"), content)
}

func (e *stage4Env) stopForSeeding(t *testing.T) {
	t.Helper()
	if used := e.stopNetDockGracefully(t, 30*time.Second); used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock stop before seeding used %s", used)
	}
	if !e.xrayIdentity.Alive() {
		t.Fatal("the adopted Xray died with NetDock; crash recovery needs a live core")
	}
}

func (e *stage4Env) restartAdopting(t *testing.T) {
	t.Helper()
	e.startNetDockAdoptingWithTLS(t, e.xrayPID, filepath.Join(e.dataDir, "config", "runtime", "current.json"), e.certPath)
	if code, body := e.waitForStatus("/health/live", http.StatusOK, 30*time.Second); code != http.StatusOK {
		t.Fatalf("live after recovery restart = %d %s\n%s", code, body, tail(e.netdockLog))
	}
	e.session = e.adminLogin(t)
}

func (e *stage4Env) snapshotRevisionFiles(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(e.dataDir, "config", "node-1")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return map[string]string{}
	}
	if err != nil {
		t.Fatalf("read revision dir: %v", err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".tmp-") {
			continue
		}
		path := filepath.Join(dir, name)
		files[path] = sha256File(t, path)
	}
	return files
}

func assertRevisionFilesUnchanged(t *testing.T, before map[string]string) {
	t.Helper()
	for path, want := range before {
		if got := sha256File(t, path); got != want {
			t.Fatalf("immutable revision file changed: %s (%s -> %s)", path, want, got)
		}
	}
}

func (e *stage4Env) auditEvidence(t *testing.T, deploymentID, action, outcome string) {
	t.Helper()
	db := openStage3DB(t, e.dbPath())
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE resource_id = ? AND action = ? AND outcome = ?`, deploymentID, action, outcome).Scan(&count); err != nil {
		t.Fatalf("read audit evidence: %v", err)
	}
	if count == 0 {
		t.Fatalf("missing audit evidence: deployment=%s action=%s outcome=%s", deploymentID, action, outcome)
	}
}

func TestStage4CrashRecoveryStates(t *testing.T) {
	e := newStage4Env(t)
	t.Logf("netdock pid=%d xray pid=%d http=%d business=%d", e.netdockPID, e.xrayPID, e.httpPort, e.business)

	// Baseline ACTIVE release.
	previous := *e.xrayIdentity
	code, raw := e.publish(t)
	if code != http.StatusOK {
		t.Fatalf("baseline publish = %d %s\nnetdock:\n%s\nxray:\n%s", code, raw, tail(e.netdockLog), tail(e.xrayLog))
	}
	baselineDeployment := parseDeployment(t, raw)
	e.refreshXrayIdentity(t, &previous)
	baselineRevision := e.activeRelease(t)
	baselineRuntime := e.runtimeCurrentHash(t)
	if baselineRevision.ContentSHA256 != baselineRuntime {
		t.Fatalf("baseline runtime %s != revision %s", baselineRuntime, baselineRevision.ContentSHA256)
	}
	immutableBefore := e.snapshotRevisionFiles(t)
	auditBefore := stage4Scalar(t, openStage3DB(t, e.dbPath()), `SELECT COUNT(*) FROM audit_logs`)
	t.Logf("baseline deployment %s ACTIVE; revision=%s", baselineDeployment.ID, baselineRevision.ID)

	// 1. VALIDATING: crash before the active file changed. Recovery rejects
	// without touching the runtime or restarting the core.
	e.stopForSeeding(t)
	seeder := newStage4Seeder(t, e)
	_, candidate1 := seeder.candidate(0)
	dep1 := seeder.createDeployment(candidate1, deployment.StateValidating)
	seeder.close()
	e.restartAdopting(t)
	e.assertXrayUnchanged(t)
	if latest := e.waitForDeploymentState(t, "node-1", "REJECTED", 10*time.Second); latest[0].ID != dep1.ID {
		t.Fatalf("latest deployment = %s, want %s", latest[0].ID, dep1.ID)
	}
	if state, code := e.persistedDeployment(t, dep1.ID); state != "REJECTED" || code != "CRASH_BEFORE_APPLY" {
		t.Fatalf("VALIDATING recovery = %s/%s, want REJECTED/CRASH_BEFORE_APPLY", state, code)
	}
	if e.runtimeCurrentHash(t) != candidate1.ContentSHA256 {
		t.Fatal("the startup checkpoint did not publish the rejected candidate's desired state")
	}
	e.auditEvidence(t, dep1.ID, "deployment.publish", "FAILURE")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Logf("crash VALIDATING -> REJECTED/CRASH_BEFORE_APPLY; no restart; the desired checkpoint is %s", candidate1.ContentSHA256[:12])

	// 2. READY: same boundary after validation.
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	_, candidate2 := seeder.candidate(1)
	dep2 := seeder.createDeployment(candidate2, deployment.StateReady)
	seeder.close()
	e.restartAdopting(t)
	e.assertXrayUnchanged(t)
	if state, code := e.persistedDeployment(t, dep2.ID); state != "REJECTED" || code != "CRASH_BEFORE_APPLY" {
		t.Fatalf("READY recovery = %s/%s, want REJECTED/CRASH_BEFORE_APPLY", state, code)
	}
	if e.runtimeCurrentHash(t) != candidate2.ContentSHA256 {
		t.Fatal("the startup checkpoint did not publish the rejected candidate's desired state")
	}
	e.auditEvidence(t, dep2.ID, "deployment.publish", "FAILURE")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Logf("crash READY -> REJECTED/CRASH_BEFORE_APPLY; no restart")

	// 3. APPLYING before activation: the active file is still the previous
	// revision, so recovery completes the rollback.
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	_, candidate3 := seeder.candidate(2)
	seeder.restorePreviousFiles()
	if got := e.runtimeCurrentHash(t); got != seeder.previous.ContentSHA256 {
		t.Fatalf("seeded runtime = %s, want previous %s", got, seeder.previous.ContentSHA256)
	}
	dep3 := seeder.createDeployment(candidate3, deployment.StateApplying)
	seeder.close()
	oldXray := *e.xrayIdentity
	e.restartAdopting(t)
	e.refreshXrayIdentity(t, &oldXray)
	if state, code := e.persistedDeployment(t, dep3.ID); state != "ROLLED_BACK" || code != "RECOVERED_ROLLBACK" {
		t.Fatalf("APPLYING-before recovery = %s/%s, want ROLLED_BACK/RECOVERED_ROLLBACK", state, code)
	}
	if active := e.activeRelease(t); active.ID != baselineRevision.ID {
		t.Fatalf("APPLYING-before active revision = %s, want %s", active.ID, baselineRevision.ID)
	}
	if got := sha256File(t, stage4ActivePath(e)); got != baselineRevision.ContentSHA256 {
		t.Fatal("APPLYING-before recovery did not restore the baseline active file")
	}
	if got := e.runtimeCurrentHash(t); got != candidate3.ContentSHA256 {
		// The rollback verified the previous runtime before returning; the
		// following startup checkpoint then published the current desired
		// state (the candidate that was never activated). Record the exact
		// observed outcome instead of claiming the rollback runtime persists.
		t.Fatalf("post-startup runtime = %s, want the desired checkpoint %s", got, candidate3.ContentSHA256)
	}
	checks3 := e.deploymentChecks(t, dep3.ID)
	if checks3[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}] != "PASS" {
		t.Fatalf("APPLYING-before ROLLBACK process check = %q, want PASS", checks3[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}])
	}
	e.auditEvidence(t, dep3.ID, "deployment.rollback", "FAILURE")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Log("crash APPLYING-before-activation -> ROLLED_BACK/RECOVERED_ROLLBACK after a restart; startup checkpoint then published current desired state")

	// 4. Activation interior: the candidate file and the runtime file were
	// written, but the database transaction did not commit. Recovery must
	// restart and verify, not trust the file hash alone.
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	prepared4, candidate4 := seeder.candidate(3)
	dep4 := seeder.createDeployment(candidate4, deployment.StateApplying)
	seeder.publishFiles(prepared4)
	seeder.close()
	if e.runtimeCurrentHash(t) != candidate4.ContentSHA256 {
		t.Fatal("the seeded activation interior does not carry the candidate runtime hash")
	}
	oldXray = *e.xrayIdentity
	e.restartAdopting(t)
	e.refreshXrayIdentity(t, &oldXray)
	if state, code := e.persistedDeployment(t, dep4.ID); state != "ACTIVE" || code != "" {
		t.Fatalf("activation-interior recovery = %s/%s, want ACTIVE; checks=%+v\nnetdock:\n%s\nxray:\n%s",
			state, code, e.deploymentChecks(t, dep4.ID), tail(e.netdockLog), tail(e.xrayLog))
	}
	if active := e.activeRelease(t); active.ID != candidate4.ID {
		t.Fatalf("activation-interior active revision = %s, want %s", active.ID, candidate4.ID)
	}
	if e.runtimeCurrentHash(t) != candidate4.ContentSHA256 {
		t.Fatal("activation-interior recovery did not publish the candidate runtime")
	}
	if got := sha256File(t, stage4ActivePath(e)); got != candidate4.ContentSHA256 {
		t.Fatal("activation-interior recovery did not publish the candidate active file")
	}
	checks4 := e.deploymentChecks(t, dep4.ID)
	if checks4[stage4CheckKey{Phase: "ACTIVE", Type: "process"}] != "PASS" ||
		checks4[stage4CheckKey{Phase: "ACTIVE", Type: "canary"}] != "PASS" {
		t.Fatalf("activation-interior ACTIVE checks = %+v, want process and canary PASS", checks4)
	}
	e.auditEvidence(t, dep4.ID, "deployment.publish", "SUCCESS")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Log("activation interior: matching disk hash was still followed by a real restart and layered health verification")

	// 5. VERIFYING: the activation committed but no terminal state was
	// persisted. Recovery verifies the candidate and marks it ACTIVE.
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	prepared5, candidate5 := seeder.candidate(4)
	dep5 := seeder.createDeployment(candidate5, deployment.StateApplying)
	seeder.activate(prepared5, candidate5)
	if err := seeder.repo.Transition(context.Background(), seeder.lease, dep5.ID,
		deployment.StateApplying, deployment.StateVerifying, seeder.generation, "", ""); err != nil {
		t.Fatalf("seed VERIFYING: %v", err)
	}
	seeder.close()
	oldXray = *e.xrayIdentity
	e.restartAdopting(t)
	e.refreshXrayIdentity(t, &oldXray)
	if state, code := e.persistedDeployment(t, dep5.ID); state != "ACTIVE" || code != "" {
		t.Fatalf("VERIFYING recovery = %s/%s, want ACTIVE; checks=%+v\nnetdock:\n%s\nxray:\n%s",
			state, code, e.deploymentChecks(t, dep5.ID), tail(e.netdockLog), tail(e.xrayLog))
	}
	if active := e.activeRelease(t); active.ID != candidate5.ID {
		t.Fatalf("VERIFYING active revision = %s, want %s", active.ID, candidate5.ID)
	}
	if e.runtimeCurrentHash(t) != candidate5.ContentSHA256 {
		t.Fatal("VERIFYING recovery did not publish the candidate runtime")
	}
	e.auditEvidence(t, dep5.ID, "deployment.publish", "SUCCESS")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Logf("crash VERIFYING -> ACTIVE after restart and health verification")

	// 6. ROLLING_BACK: the candidate is active and the rollback was
	// interrupted. Recovery restores the verified previous revision.
	previousRevision := e.activeRelease(t)
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	prepared6, candidate6 := seeder.candidate(5)
	dep6 := seeder.createDeployment(candidate6, deployment.StateApplying)
	seeder.activate(prepared6, candidate6)
	for _, step := range []struct{ from, to deployment.State }{
		{deployment.StateApplying, deployment.StateVerifying},
		{deployment.StateVerifying, deployment.StateRollingBack},
	} {
		if err := seeder.repo.Transition(context.Background(), seeder.lease, dep6.ID,
			step.from, step.to, seeder.generation, "", ""); err != nil {
			t.Fatalf("seed rollback transition %s -> %s: %v", step.from, step.to, err)
		}
	}
	seeder.close()
	oldXray = *e.xrayIdentity
	e.restartAdopting(t)
	e.refreshXrayIdentity(t, &oldXray)
	if state, code := e.persistedDeployment(t, dep6.ID); state != "ROLLED_BACK" || code != "RECOVERED_ROLLBACK" {
		t.Fatalf("ROLLING_BACK recovery = %s/%s, want ROLLED_BACK/RECOVERED_ROLLBACK", state, code)
	}
	if active := e.activeRelease(t); active.ID != previousRevision.ID {
		t.Fatalf("ROLLING_BACK active revision = %s, want %s", active.ID, previousRevision.ID)
	}
	if got := sha256File(t, stage4ActivePath(e)); got != previousRevision.ContentSHA256 {
		t.Fatal("ROLLING_BACK recovery did not restore the previous active file")
	}
	if got := e.runtimeCurrentHash(t); got != candidate6.ContentSHA256 {
		// As in the APPLYING-before case, the rollback verified the previous
		// runtime first; startup then checkpointed the current desired state.
		t.Fatalf("post-startup runtime = %s, want the desired checkpoint %s", got, candidate6.ContentSHA256)
	}
	checks6 := e.deploymentChecks(t, dep6.ID)
	if checks6[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}] != "PASS" {
		t.Fatalf("ROLLING_BACK ROLLBACK process check = %q, want PASS", checks6[stage4CheckKey{Phase: "ROLLBACK", Type: "process"}])
	}
	e.auditEvidence(t, dep6.ID, "deployment.rollback", "FAILURE")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Log("crash ROLLING_BACK -> ROLLED_BACK/RECOVERED_ROLLBACK; previous active revision restored, startup checkpoint published current desired state")

	// 7. Tampered runtime while VERIFYING: the disk hash matches neither
	// revision. Recovery must not infer ACTIVE from the file; it enters
	// DEGRADED, startup recovery must not overwrite the unknown content, and
	// readiness must not report a usable core.
	e.stopForSeeding(t)
	seeder = newStage4Seeder(t, e)
	_, candidate7 := seeder.candidate(0)
	dep7 := seeder.createDeployment(candidate7, deployment.StateVerifying)
	seeder.close()
	const tampered = "runtime content that Xray never loaded\n"
	writeStage4Atomic(t, filepath.Join(e.dataDir, "config", "runtime", "current.json"), []byte(tampered))
	tamperedHash := sha256HexBytes([]byte(tampered))
	if tamperedHash == candidate7.ContentSHA256 || tamperedHash == previousRevision.ContentSHA256 {
		t.Fatal("the tampered runtime collides with a revision hash")
	}
	oldXray = *e.xrayIdentity
	e.restartAdopting(t)
	e.assertXrayUnchanged(t)
	if state, code := e.persistedDeployment(t, dep7.ID); state != "DEGRADED" || code != "UNKNOWN_ACTIVE_CONTENT" {
		t.Fatalf("tampered runtime recovery = %s/%s, want DEGRADED/UNKNOWN_ACTIVE_CONTENT", state, code)
	}
	if got := e.runtimeCurrentHash(t); got != tamperedHash {
		t.Fatalf("recovery overwrote the tampered runtime: %s -> %s", tamperedHash, got)
	}
	time.Sleep(2 * time.Second)
	if got := e.runtimeCurrentHash(t); got != tamperedHash {
		t.Fatalf("the startup checkpoint overwrote the DEGRADED runtime: %s -> %s", tamperedHash, got)
	}
	if code, body := e.get("/health/ready", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("readiness after tampered recovery = %d %s, want 503", code, body)
	}
	if code, body := e.apiDo(t, http.MethodGet, "/api/v1/deployments?node_id=node-1", nil, e.session, ""); code != http.StatusOK ||
		!bytes.Contains(body, []byte(`"DEGRADED"`)) {
		t.Fatalf("deployment diagnostics after tampered recovery = %d %s", code, body)
	}
	if code, body := e.apiDo(t, http.MethodGet, "/api/v1/users?node_id=node-1", nil, e.session, ""); code != http.StatusOK {
		t.Fatalf("read-only users after tampered recovery = %d %s", code, body)
	}
	e.auditEvidence(t, dep7.ID, "deployment.degraded", "FAILURE")
	assertRevisionFilesUnchanged(t, immutableBefore)
	t.Log("tampered runtime: disk RuntimeHash alone did not yield ACTIVE; recovery entered DEGRADED and health stayed 503")

	// A newer deployment is blocked, so the DEGRADED evidence cannot be
	// overwritten through the API.
	if code, raw := e.publish(t); code != http.StatusConflict || !bytes.Contains(raw, []byte(`"code":"DEGRADED"`)) {
		t.Fatalf("publish after tampered recovery = %d %s, want 409 DEGRADED", code, raw)
	}
	if got := stage4Scalar(t, openStage3DB(t, e.dbPath()), `SELECT COUNT(*) FROM audit_logs`); got < auditBefore {
		t.Fatalf("audit history shrank: %d < %d", got, auditBefore)
	}
	if got := stage4Scalar(t, openStage3DB(t, e.dbPath()), `SELECT COUNT(*) FROM config_revisions
		WHERE node_id = 'node-1' AND kind = 'RELEASE' AND state = 'ACTIVE'`); got > 1 {
		t.Fatalf("multiple ACTIVE release revisions after recovery: %d", got)
	}

	// Cleanup.
	if used := e.stopNetDockGracefully(t, 30*time.Second); used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("final NetDock shutdown used %s", used)
	}
	termination, err := e.registry.Terminate(e.xrayPID, 10*time.Second)
	if err != nil {
		t.Fatalf("terminate test Xray: %v", err)
	}
	if e.netdockIdentity.Alive() || e.xrayIdentity.Alive() {
		t.Fatal("a test process survived cleanup")
	}
	if !portFree(10085) || !portFree(e.httpPort) || !portFree(e.business) {
		t.Fatal("a test port is still bound after cleanup")
	}
	t.Logf("crash recovery cleanup: netdock=SIGTERM xray=%s; ports released", termination)
}

// TestStage4TrueCrashLeaseRecoveryBlocker records a real SIGKILL boundary.
// The test-only netdock-e2e controller crash decorator kills the NetDock test
// process after the controlled restart of a publish. Recovery state is real
// (candidate ACTIVE, runtime written, deployment APPLYING), but the node
// mutation lease is still persisted with its 5-minute TTL: an immediate
// restart cannot acquire it, so startup recovery is blocked until expiry.
//
// This test passes only as evidence of truthful non-recovery. It deliberately
// does not claim true-crash convergence to ACTIVE.
func TestStage4TrueCrashLeaseRecoveryBlocker(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "crash.marker")
	t.Setenv("NETDOCK_E2E_CRASH_AFTER_RESTART", "1")
	t.Setenv("NETDOCK_E2E_CRASH_MARKER", marker)
	e := newStage4Env(t)

	body, _ := json.Marshal(map[string]any{"node_id": "node-1"})
	request, _ := http.NewRequest(http.MethodPost,
		"http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/config/deploy", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Cookie", e.session.cookie)
	request.Header.Set("X-CSRF-Token", e.session.csrf)
	response, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("the crash-armed publish unexpectedly completed")
	}
	select {
	case <-e.netdockDone:
	case <-time.After(30 * time.Second):
		t.Fatal("the crash-armed NetDock process did not exit")
	}
	exitErr, ok := e.netdockWaitErr.(*exec.ExitError)
	if !ok {
		t.Fatalf("NetDock exit error = %v, want an ExitError from SIGKILL", e.netdockWaitErr)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("NetDock wait status = %+v, want SIGKILL", status)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the crash marker is missing: %v", err)
	}
	if e.netdockIdentity.Alive() {
		t.Fatal("the SIGKILLed NetDock process is still alive")
	}
	old := *e.xrayIdentity
	e.refreshXrayIdentity(t, &old)
	if !e.xrayIdentity.Alive() {
		t.Fatal("the core did not survive the NetDock SIGKILL")
	}

	db := openStage3DB(t, e.dbPath())
	var deploymentID, state, candidateID, activeID, candidateHash string
	if err := db.QueryRow(`SELECT id, state, candidate_revision_id FROM deployments
		ORDER BY started_at_ms DESC, rowid DESC LIMIT 1`).Scan(&deploymentID, &state, &candidateID); err != nil {
		t.Fatalf("read crashed deployment: %v", err)
	}
	if state != "APPLYING" {
		t.Fatalf("crashed deployment state = %s, want APPLYING", state)
	}
	if err := db.QueryRow(`SELECT active_revision_id FROM nodes WHERE id = 'node-1'`).Scan(&activeID); err != nil {
		t.Fatalf("read node pointer: %v", err)
	}
	if activeID != candidateID {
		t.Fatalf("node active revision = %s, want the candidate %s", activeID, candidateID)
	}
	if err := db.QueryRow(`SELECT content_sha256 FROM config_revisions WHERE id = ?`, candidateID).Scan(&candidateHash); err != nil {
		t.Fatalf("read candidate hash: %v", err)
	}
	if got := e.runtimeCurrentHash(t); got != candidateHash {
		t.Fatalf("post-crash runtime = %s, want the activated candidate %s", got, candidateHash)
	}
	t.Logf("true SIGKILL after restart: deployment %s APPLYING, candidate %s ACTIVE, runtime written", deploymentID, candidateID)

	// Restart NetDock. The persisted lease still belongs to the dead process,
	// so recovery cannot acquire it until the 5-minute TTL expires.
	t.Setenv("NETDOCK_E2E_CRASH_AFTER_RESTART", "0")
	e.restartAdopting(t)
	e.assertXrayUnchanged(t)
	if code, body := e.get("/health/ready", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("readiness after true crash without recovery = %d %s, want 503", code, body)
	}
	latest := e.waitForDeploymentState(t, "node-1", "APPLYING", 10*time.Second)
	if latest[0].ID != deploymentID {
		t.Fatalf("latest deployment = %s, want the crashed %s", latest[0].ID, deploymentID)
	}
	var ownerKind string
	var liveLease int
	if err := db.QueryRow(`SELECT owner_kind,
		CASE WHEN lease_expires_at_ms > CAST(unixepoch('subsec')*1000 AS INTEGER) THEN 1 ELSE 0 END
		FROM node_mutation_leases WHERE node_id = 'node-1'`).Scan(&ownerKind, &liveLease); err != nil {
		t.Fatalf("read lease: %v", err)
	}
	if ownerKind != "DEPLOYMENT" || liveLease != 1 {
		t.Fatalf("lease after true crash = %s/live=%d, want a live DEPLOYMENT lease", ownerKind, liveLease)
	}
	logTail := tail(e.netdockLog)
	if !strings.Contains(logTail, "lease held by another owner") {
		t.Fatalf("startup recovery did not report the live lease:\n%s", logTail)
	}
	var successAudits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE resource_id = ?
		AND action = 'deployment.publish' AND outcome = 'SUCCESS'`, deploymentID).Scan(&successAudits); err != nil {
		t.Fatalf("count publication audits: %v", err)
	}
	if successAudits != 0 {
		t.Fatalf("the crashed deployment has %d success audit(s); ACTIVE was not proven", successAudits)
	}
	t.Log("BLOCKED: immediate true-crash recovery waits for the stale lease TTL; deployment remains APPLYING and readiness stays 503")

	if used := e.stopNetDockGracefully(t, 30*time.Second); used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("final NetDock shutdown used %s", used)
	}
	termination, err := e.registry.Terminate(e.xrayPID, 10*time.Second)
	if err != nil {
		t.Fatalf("terminate test Xray: %v", err)
	}
	if e.netdockIdentity.Alive() || e.xrayIdentity.Alive() {
		t.Fatal("a test process survived cleanup")
	}
	if !portFree(10085) || !portFree(e.httpPort) || !portFree(e.business) {
		t.Fatal("a test port is still bound after cleanup")
	}
	t.Logf("true-crash cleanup: netdock exit=SIGKILL then SIGTERM, xray=%s; ports released", termination)
}
