//go:build e2e

package cases

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"netdock/internal/database"
)

type e2eAuth struct {
	cookie string
	csrf   string
	role   string
}

func (e *stage1Env) api(t *testing.T, method, path string, body []byte, auth *e2eAuth) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if auth != nil {
		request.Header.Set("Cookie", auth.cookie)
		request.Header.Set("X-CSRF-Token", auth.csrf)
	}
	response, err := e.httpClient().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	content, _ := io.ReadAll(response.Body)
	return response.StatusCode, content
}

func (e *stage1Env) apiKey(t *testing.T, method, path string, body []byte, auth *e2eAuth, idempotencyKey string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(e.httpPort)+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if auth != nil {
		request.Header.Set("Cookie", auth.cookie)
		request.Header.Set("X-CSRF-Token", auth.csrf)
	}
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	response, err := e.httpClient().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	content, _ := io.ReadAll(response.Body)
	return response.StatusCode, content
}

func (e *stage1Env) apiWithBusyRetry(t *testing.T, method, path string, body []byte, auth *e2eAuth) (int, []byte) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, content := e.api(t, method, path, body, auth)
		if code != http.StatusConflict || (!strings.Contains(string(content), `"BUSY"`) &&
			!strings.Contains(string(content), `"DEPLOYMENT_IN_PROGRESS"`)) {
			return code, content
		}
		if time.Now().After(deadline) {
			return code, content
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (e *stage1Env) loginAPI(t *testing.T, username, password string) *e2eAuth {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	request, _ := http.NewRequest(http.MethodPost,
		"http://127.0.0.1:"+strconv.Itoa(e.httpPort)+"/api/v1/auth/login", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response, err := e.httpClient().Do(request)
	if err != nil {
		t.Fatalf("login %s: %v", username, err)
	}
	defer response.Body.Close()
	content, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d %s\n%s", username, response.StatusCode, content, tail(e.netdockLog))
	}
	var parsed struct {
		CSRFToken string `json:"csrf_token"`
		Role      string `json:"role"`
	}
	if err := json.Unmarshal(content, &parsed); err != nil || parsed.CSRFToken == "" {
		t.Fatalf("login response: %s", content)
	}
	var cookie string
	for _, header := range response.Header.Values("Set-Cookie") {
		if strings.Contains(header, "netdock_session=") {
			cookie = strings.SplitN(header, ";", 2)[0]
		}
	}
	if cookie == "" {
		t.Fatalf("login %s returned no session cookie", username)
	}
	return &e2eAuth{cookie: cookie, csrf: parsed.CSRFToken, role: parsed.Role}
}

// refreshCoreIdentity waits for the supervised core to be a new process and
// registers its verified identity, after a deployment or manual restart.
func (e *stage1Env) refreshCoreIdentity(t *testing.T) int {
	t.Helper()
	old := e.xrayPID
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		content, err := os.ReadFile(filepath.Join(e.workdir, "xray.pid"))
		if err == nil {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(content)))
			if convErr == nil && pid > 0 && pid != old && processAlive(pid) {
				identity, err := e.registry.Register(pid, e.workdir)
				if err != nil {
					time.Sleep(100 * time.Millisecond)
					continue
				}
				e.xrayPID = pid
				e.xrayIdentity = identity
				e.waitForStatus("/health/ready", http.StatusOK, 60*time.Second)
				return pid
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the core was not restarted (old pid %d)\nnetdock:\n%s\nxray:\n%s", old, tail(e.netdockLog), tail(e.xrayLog))
	return 0
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat(fmt.Sprintf("/proc/%d/stat", pid))
	return err == nil
}

func waitPortFree(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if portFree(port) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("port %d is still bound", port)
}

func tlsCanaryCheck(t *testing.T, port int, certPath, serverName string) {
	t.Helper()
	pem, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("cannot parse the test certificate")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp",
		"127.0.0.1:"+strconv.Itoa(port), &tls.Config{
			RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12,
		})
	if err != nil {
		t.Fatalf("TLS canary on %d failed: %v", port, err)
	}
	_ = conn.Close()
}

func (e *stage1Env) readDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(e.dataDir, "netdock.db"), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type deploymentBody struct {
	ID                  string `json:"id"`
	NodeID              string `json:"node_id"`
	CandidateRevisionID string `json:"candidate_revision_id"`
	PreviousRevisionID  string `json:"previous_revision_id"`
	State               string `json:"state"`
	ErrorCode           string `json:"error_code"`
}

func (e *stage1Env) deploy(t *testing.T, auth *e2eAuth) deploymentBody {
	t.Helper()
	code, content := e.apiWithBusyRetry(t, http.MethodPost, "/api/v1/config/deploy",
		[]byte(`{"node_id":"node-1"}`), auth)
	if code != http.StatusOK {
		t.Fatalf("deploy = %d %s\n%s\n%s", code, content, tail(e.netdockLog), tail(e.xrayLog))
	}
	var dep deploymentBody
	if err := json.Unmarshal(content, &dep); err != nil {
		t.Fatalf("parse deployment: %v (%s)", err, content)
	}
	if dep.State != "ACTIVE" {
		t.Fatalf("deployment state = %s (%s)\n%s", dep.State, dep.ErrorCode, tail(e.netdockLog))
	}
	e.refreshCoreIdentity(t)
	return dep
}

func copyFile(t *testing.T, source, target string) {
	t.Helper()
	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	if err := os.WriteFile(target, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", target, err)
	}
}

// TestStage5ManagementAPI exercises the Phase 1.1 management surface against
// the real pinned Xray binary: fenced inbound CRUD, draft validation, deploy,
// rollback, manual restart, manual reconcile, operation retry, RBAC and the
// system/audit/traffic reads.
func TestStage5ManagementAPI(t *testing.T) {
	e := newStage1Env(t)
	certPath, keyPath := writeStage1Certificate(t, e.workdir)
	e.seedDatabase(certPath, keyPath)
	runtimeConfig := e.writeRuntimeConfig(certPath, keyPath)

	tlsDir := filepath.Join(e.dataDir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatalf("mkdir tls dir: %v", err)
	}
	copyFile(t, certPath, filepath.Join(tlsDir, "cert.pem"))
	copyFile(t, keyPath, filepath.Join(tlsDir, "key.pem"))

	e.healthCert = certPath
	e.healthServerName = "example.com"
	e.bootstrapAdmin()
	e.startNetDock(runtimeConfig)
	e.waitForStatus("/health/ready", http.StatusOK, 60*time.Second)
	initialPID := e.xrayPID
	owner := e.loginAPI(t, "admin", stage1AdminPassword)
	if owner.role != "OWNER" {
		t.Fatalf("bootstrap role = %q, want OWNER", owner.role)
	}

	// System status is truthful and layered.
	code, content := e.api(t, http.MethodGet, "/api/v1/system/status", nil, owner)
	if code != http.StatusOK {
		t.Fatalf("system status = %d %s", code, content)
	}
	var status struct {
		NodeID string `json:"node_id"`
		Core   struct {
			Running         bool   `json:"running"`
			Version         string `json:"version"`
			VersionVerified bool   `json:"version_verified"`
			StatsAvailable  bool   `json:"stats_available"`
		} `json:"core"`
		Workers []struct {
			Name    string `json:"name"`
			Running bool   `json:"running"`
		} `json:"workers"`
	}
	if err := json.Unmarshal(content, &status); err != nil {
		t.Fatalf("parse status: %v", err)
	}
	if !status.Core.Running || !status.Core.VersionVerified || status.Core.Version != "26.10.21" || !status.Core.StatsAvailable {
		t.Fatalf("core status = %+v", status.Core)
	}
	collectorRunning := false
	for _, worker := range status.Workers {
		if worker.Name == "traffic_collector" && worker.Running {
			collectorRunning = true
		}
	}
	if !collectorRunning {
		t.Fatalf("workers = %+v", status.Workers)
	}
	t.Logf("system status: node=%s core=%s workers=%d", status.NodeID, status.Core.Version, len(status.Workers))

	// RBAC: viewer is read-only and cannot read the raw draft.
	code, content = e.api(t, http.MethodPost, "/api/v1/admins",
		[]byte(`{"username":"stage5-viewer","password":"viewer-correct-horse-battery","role":"VIEWER"}`), owner)
	if code != http.StatusCreated {
		t.Fatalf("create viewer = %d %s", code, content)
	}
	viewer := e.loginAPI(t, "stage5-viewer", "viewer-correct-horse-battery")
	if viewer.role != "VIEWER" {
		t.Fatalf("viewer role = %q", viewer.role)
	}
	if code, _ := e.api(t, http.MethodGet, "/api/v1/users", nil, viewer); code != http.StatusOK {
		t.Fatalf("viewer users = %d", code)
	}
	if code, _ := e.api(t, http.MethodGet, "/api/v1/config/draft?node_id=node-1", nil, viewer); code != http.StatusForbidden {
		t.Fatalf("viewer draft read = %d, want 403", code)
	}

	// Initial release (rev1) of the seed configuration.
	firstDeploy := e.deploy(t, owner)
	if firstDeploy.CandidateRevisionID == "" || e.xrayPID == initialPID {
		t.Fatalf("initial deploy did not restart the core: %+v", firstDeploy)
	}
	t.Logf("rev1=%s deploy=%s xray pid %d -> %d", firstDeploy.CandidateRevisionID, firstDeploy.ID, initialPID, e.xrayPID)

	// Fenced inbound creation with controlled TLS references.
	newPort := freePort(t)
	inboundBody := []byte(fmt.Sprintf(`{"node_id":"node-1","tag":"stage5-trojan","protocol":"TROJAN",
		"listen_address":"0.0.0.0","listen_port":%d,"enabled":true,
		"tls":{"server_name":"example.com","certificate_ref":"cert.pem","key_ref":"key.pem","alpn":["h2"]}}`, newPort))
	code, content = e.api(t, http.MethodPost, "/api/v1/inbounds", inboundBody, owner)
	if code != http.StatusCreated {
		t.Fatalf("create inbound = %d %s\n%s", code, content, tail(e.netdockLog))
	}
	if strings.Contains(string(content), tlsDir) || strings.Contains(string(content), "certificateFile") {
		t.Fatalf("the inbound response leaks a TLS path: %s", content)
	}
	var created struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
		Tag      string `json:"tag"`
	}
	if err := json.Unmarshal(content, &created); err != nil {
		t.Fatalf("parse inbound: %v", err)
	}
	if created.Revision != 1 || created.Tag != "stage5-trojan" {
		t.Fatalf("created inbound = %+v", created)
	}
	if code, _ := e.api(t, http.MethodPost, "/api/v1/inbounds", []byte(fmt.Sprintf(
		`{"node_id":"node-1","tag":"bad-tls","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":%d,"enabled":true,
		 "tls":{"certificate_ref":"/etc/passwd","key_ref":"key.pem"}}`, freePort(t))), owner); code != http.StatusBadRequest {
		t.Fatalf("absolute TLS reference accepted: %d", code)
	}

	// Optimistic update, then publish the second release.
	code, content = e.api(t, http.MethodPatch, "/api/v1/inbounds/"+created.ID,
		[]byte(`{"expected_revision":1,"tag":"stage5-trojan-renamed"}`), owner)
	if code != http.StatusOK || !strings.Contains(string(content), "stage5-trojan-renamed") {
		t.Fatalf("update inbound = %d %s", code, content)
	}
	secondDeploy := e.deploy(t, owner)
	tlsCanaryCheck(t, newPort, certPath, "example.com")
	tlsCanaryCheck(t, e.business, certPath, "example.com")
	t.Logf("rev2=%s: listener %d is live and owned by xray pid %d", secondDeploy.CandidateRevisionID, newPort, e.xrayPID)

	// Immutable revision detail never exposes the content path.
	code, content = e.api(t, http.MethodGet, "/api/v1/config/revisions/"+secondDeploy.CandidateRevisionID, nil, owner)
	if code != http.StatusOK {
		t.Fatalf("revision detail = %d %s", code, content)
	}
	if strings.Contains(string(content), "content_path") ||
		strings.Contains(string(content), filepath.Join(e.dataDir, "config")) {
		t.Fatalf("revision detail leaks a path: %s", content)
	}
	var detail struct {
		Summary struct {
			Inbounds []struct {
				Tag string `json:"tag"`
			} `json:"inbounds"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(content, &detail); err != nil {
		t.Fatalf("parse revision detail: %v", err)
	}
	found := false
	for _, inbound := range detail.Summary.Inbounds {
		if inbound.Tag == "stage5-trojan-renamed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("revision summary lacks the new inbound: %s", content)
	}

	// Manual reconcile and restart.
	code, content = e.apiWithBusyRetry(t, http.MethodPost, "/api/v1/runtime/reconcile", []byte(`{"node_id":"node-1"}`), owner)
	if code != http.StatusOK || !strings.Contains(string(content), `"complete":true`) {
		t.Fatalf("reconcile = %d %s", code, content)
	}
	beforeRestart := e.xrayPID
	code, content = e.apiWithBusyRetry(t, http.MethodPost, "/api/v1/runtime/restart", []byte(`{"node_id":"node-1"}`), owner)
	if code != http.StatusOK || !strings.Contains(string(content), `"outcome":"COMPLETED"`) {
		t.Fatalf("manual restart = %d %s\n%s", code, content, tail(e.netdockLog))
	}
	e.refreshCoreIdentity(t)
	if e.xrayPID == beforeRestart {
		t.Fatalf("manual restart did not change the core pid %d", beforeRestart)
	}
	tlsCanaryCheck(t, newPort, certPath, "example.com")

	// Roll back to the first release; the desired new inbound is missing from
	// the restored content, so the result is ACTIVE_WITH_DESIRED_DRIFT.
	code, content = e.apiWithBusyRetry(t, http.MethodPost, "/api/v1/config/rollback",
		[]byte(`{"node_id":"node-1","revision_id":"`+firstDeploy.CandidateRevisionID+`"}`), owner)
	if code != http.StatusOK {
		t.Fatalf("rollback = %d %s\n%s", code, content, tail(e.netdockLog))
	}
	var rollback deploymentBody
	if err := json.Unmarshal(content, &rollback); err != nil {
		t.Fatalf("parse rollback: %v", err)
	}
	if rollback.State != "ACTIVE" || rollback.ErrorCode != "ACTIVE_WITH_DESIRED_DRIFT" {
		t.Fatalf("rollback deployment = %+v", rollback)
	}
	e.refreshCoreIdentity(t)
	waitPortFree(t, newPort)
	tlsCanaryCheck(t, e.business, certPath, "example.com")
	t.Logf("rollback to rev1: state=%s code=%s; listener %d closed", rollback.State, rollback.ErrorCode, newPort)

	// Delete the unreferenced new inbound and publish the current desired
	// state again.
	code, content = e.api(t, http.MethodDelete,
		"/api/v1/inbounds/"+created.ID+"?expected_revision=2", nil, owner)
	if code != http.StatusNoContent {
		t.Fatalf("delete inbound = %d %s", code, content)
	}
	thirdDeploy := e.deploy(t, owner)
	waitPortFree(t, newPort)
	t.Logf("rev3=%s after inbound delete", thirdDeploy.CandidateRevisionID)

	// Create a real user on the seeded inbound; the credential makes the
	// inbound referenced and proves the delete protection over the real API.
	code, content = e.apiKey(t, http.MethodPost, "/api/v1/users", []byte(
		`{"node_id":"node-1","inbound_id":"ib-1","display_name":"stage5-user","protocol":"TROJAN","secret":"stage5-user-secret"}`),
		owner, "stage5-user-create")
	if code != http.StatusCreated {
		t.Fatalf("create user = %d %s\n%s", code, content, tail(e.netdockLog))
	}
	code, content = e.api(t, http.MethodDelete, "/api/v1/inbounds/ib-1?expected_revision=1", nil, owner)
	if code != http.StatusConflict || !strings.Contains(string(content), "INBOUND_IN_USE") {
		t.Fatalf("referenced inbound delete = %d %s", code, content)
	}

	db := e.readDB(t)
	var generation int64
	var credentialID string
	userDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(userDeadline) {
		if err := db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err == nil {
			if err := db.QueryRow(`SELECT id FROM user_credentials WHERE desired_present=1 LIMIT 1`).Scan(&credentialID); err == nil {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if credentialID == "" {
		t.Fatalf("the user credential was not created\n%s", tail(e.netdockLog))
	}
	// Let the create operation converge before seeding the retry fixture.
	convergeDeadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(convergeDeadline) {
		var state string
		if err := db.QueryRow(`SELECT state FROM runtime_user_operations
			WHERE credential_id = ? ORDER BY created_at_ms DESC LIMIT 1`, credentialID).Scan(&state); err == nil && state == "SUCCEEDED" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := db.Exec(`INSERT INTO runtime_user_operations
		(id,node_id,credential_id,operation,target_generation,state,attempts,idempotency_key,error_code,created_at_ms,updated_at_ms)
		VALUES ('op-retry-e2e','node-1',?,'ADD',?,'FAILED',3,'retry-e2e-fixture','TEST_FAILURE',0,0)`,
		credentialID, generation); err != nil {
		t.Fatalf("insert failed operation: %v", err)
	}
	code, content = e.api(t, http.MethodPost, "/api/v1/operations/op-retry-e2e/retry", nil, owner)
	if code != http.StatusAccepted || !strings.Contains(string(content), `"state":"PENDING"`) {
		t.Fatalf("retry operation = %d %s", code, content)
	}
	retryDeadline := time.Now().Add(30 * time.Second)
	var operationState string
	for time.Now().Before(retryDeadline) {
		if err := db.QueryRow(`SELECT state FROM runtime_user_operations WHERE id='op-retry-e2e'`).Scan(&operationState); err != nil {
			t.Fatalf("read operation: %v", err)
		}
		if operationState == "SUCCEEDED" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if operationState != "SUCCEEDED" {
		t.Fatalf("retried operation state = %s\n%s", operationState, tail(e.netdockLog))
	}
	t.Logf("operation retry converged: state=%s generation=%d", operationState, generation)

	// Raw draft save and pinned validation.
	draftPort := freePort(t)
	draftDoc := map[string]any{
		"api":   map[string]any{"tag": "api", "services": []string{"HandlerService", "StatsService"}},
		"stats": map[string]any{},
		"inbounds": []any{
			map[string]any{"tag": "api", "listen": "127.0.0.1", "port": 10085,
				"protocol": "dokodemo-door", "settings": map[string]any{}},
			map[string]any{"tag": "draft-trojan", "listen": "0.0.0.0", "port": draftPort,
				"protocol": "trojan",
				"settings": map[string]any{"clients": []any{map[string]any{
					"email": "nd:draft", "password": "draft-e2e-secret"}}},
				"streamSettings": map[string]any{"security": "tls", "tlsSettings": map[string]any{
					"certificates": []any{map[string]any{
						"certificateFile": filepath.Join(tlsDir, "cert.pem"),
						"keyFile":         filepath.Join(tlsDir, "key.pem")}}}}},
		},
	}
	draftContent, _ := json.Marshal(draftDoc)
	saveBody, _ := json.Marshal(map[string]any{"node_id": "node-1", "content": json.RawMessage(draftContent)})
	code, content = e.api(t, http.MethodPut, "/api/v1/config/draft", saveBody, owner)
	if code != http.StatusOK {
		t.Fatalf("save draft = %d %s", code, content)
	}
	code, content = e.api(t, http.MethodPost, "/api/v1/config/validate", []byte(`{"node_id":"node-1"}`), owner)
	if code != http.StatusOK {
		t.Fatalf("validate draft = %d %s\n%s", code, content, tail(e.netdockLog))
	}
	var validation struct {
		Valid         bool     `json:"valid"`
		PinnedChecked bool     `json:"pinned_checked"`
		Validator     string   `json:"validator"`
		Errors        []string `json:"errors"`
	}
	if err := json.Unmarshal(content, &validation); err != nil {
		t.Fatalf("parse validation: %v", err)
	}
	if !validation.Valid || !validation.PinnedChecked || !strings.Contains(validation.Validator, "xray") {
		t.Fatalf("draft validation = %+v (%s)", validation, content)
	}
	t.Logf("draft validated by %s (pinned=%v)", validation.Validator, validation.PinnedChecked)

	// Audit reads expose the mutations without content.
	code, content = e.api(t, http.MethodGet, "/api/v1/audit-logs?action=inbound.create&limit=10", nil, owner)
	if code != http.StatusOK || !strings.Contains(string(content), "inbound.create") {
		t.Fatalf("audit read = %d %s", code, content)
	}
	if strings.Contains(string(content), "draft-e2e-secret") || strings.Contains(string(content), tlsDir) {
		t.Fatalf("audit read leaks sensitive content: %s", content)
	}

	// Traffic reads are bounded and explicit about integrity.
	since := time.Now().Add(-time.Hour).UnixMilli()
	until := time.Now().Add(time.Hour).UnixMilli()
	query := fmt.Sprintf("?node_id=node-1&since_ms=%d&until_ms=%d", since, until)
	code, content = e.api(t, http.MethodGet, "/api/v1/traffic/series"+query, nil, owner)
	if code != http.StatusOK || !strings.Contains(string(content), `"integrity"`) {
		t.Fatalf("traffic series = %d %s", code, content)
	}
	code, content = e.api(t, http.MethodGet, "/api/v1/traffic/ranking"+query, nil, owner)
	if code != http.StatusOK || !strings.Contains(string(content), `"gaps"`) {
		t.Fatalf("traffic ranking = %d %s", code, content)
	}

	// Viewer mutation is rejected by the real router.
	if code, body := e.api(t, http.MethodPost, "/api/v1/runtime/restart", []byte(`{"node_id":"node-1"}`), viewer); code != http.StatusForbidden {
		t.Fatalf("viewer restart = %d %s", code, body)
	}

	// A final truthful status still reports a healthy, version-verified core.
	code, content = e.api(t, http.MethodGet, "/api/v1/system/status", nil, owner)
	if code != http.StatusOK || !strings.Contains(string(content), `"version_verified":true`) {
		t.Fatalf("final status = %d %s", code, content)
	}
	t.Logf("stage5 complete: xray pid=%d business=%d", e.xrayPID, e.business)
}
