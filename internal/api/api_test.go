package api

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
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/config"
	"netdock/internal/control"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/diagnostic"
	"netdock/internal/inbound"
	"netdock/internal/monitoring"
	"netdock/internal/nodes"
	"netdock/internal/operations"
	"netdock/internal/policy"
	"netdock/internal/secret"
	"netdock/internal/subscription"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	return db
}

type fakeReadiness struct {
	mu     sync.Mutex
	ready  bool
	reason string
}

func (f *fakeReadiness) Ready(context.Context) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready, f.reason
}

func (f *fakeReadiness) set(ready bool, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ready, f.reason = ready, reason
}

type fakeDeployer struct {
	mu  sync.Mutex
	req deployment.Request
	dep *deployment.Deployment
	err error
}

func (f *fakeDeployer) Publish(_ context.Context, req deployment.Request) (*deployment.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.req = req
	return f.dep, f.err
}

type apiEnv struct {
	db           *sql.DB
	engine       *gin.Engine
	userRepo     *user.Repository
	readiness    *fakeReadiness
	deployer     *fakeDeployer
	inboundSvc   *inbound.Service
	tlsDir       string
	store        *config.Store
	drafts       *config.DraftService
	rollbacker   *fakeRollbacker
	operator     *fakeOperator
	system       *fakeSystem
	monitor      *monitoring.Service
	webhooks     *monitoring.WebhookStore
	diagnostics  *diagnostic.Service
	controlNodes *control.NodeService
	enrollment   *control.EnrollmentService
	commands     *control.CommandService
	effective    *apiEffectiveConfig
	configApply  *apiConfigApply
	adminRepo    *auth.AdminRepository
	adminName    string
	password     string
}

func newAPIEnv(t *testing.T) *apiEnv {
	t.Helper()
	db := testDB(t)
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port, transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','node-1','trojan-tls','trojan',1,'0.0.0.0',8443,
		        '{"network":"tcp","security":"tls"}',
		        '{"enabled":true,"serverName":"example.com","certificateFile":"/tmp/netdock-test/cert.pem","keyFile":"/tmp/netdock-test/key.pem","alpn":["h2","http/1.1"]}',
		        0,0)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	userRepo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	subscriptionTokens, err := subscription.NewTokenService(db, key, time.Now)
	if err != nil {
		t.Fatalf("subscription.NewTokenService: %v", err)
	}
	subscriptionConfigs, err := subscription.NewConfigStore(db)
	if err != nil {
		t.Fatalf("subscription.NewConfigStore: %v", err)
	}
	subscriptionService, err := subscription.NewService(subscription.ServiceConfig{
		Tokens: subscriptionTokens, Users: userRepo, Configs: subscriptionConfigs,
		PublicBaseURL: "https://panel.example.com",
	})
	if err != nil {
		t.Fatalf("subscription.NewService: %v", err)
	}
	userService, err := user.NewService(user.ServiceConfig{
		DB: db, Repo: userRepo, Coordinator: coordination.NewCoordinator(db),
		Gate: deployment.NewRepository(db),
	})
	if err != nil {
		t.Fatalf("user.NewService: %v", err)
	}
	if _, err := userService.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice", Protocol: core.ProtocolTrojan,
		Secret: "setup-secret", IdempotencyKey: "setup-1",
	}); err != nil {
		t.Fatalf("create setup user: %v", err)
	}
	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	adminRepo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		t.Fatalf("NewAdminRepository: %v", err)
	}
	const username, password = "admin", "correct horse battery staple"
	if _, err := adminRepo.Create(context.Background(), username, password); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sessions, err := auth.NewSessionManager(db, auth.SessionConfig{TTL: time.Hour, Secure: false})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	readiness := &fakeReadiness{}
	deployer := &fakeDeployer{dep: &deployment.Deployment{ID: "dep-1", NodeID: "node-1", State: deployment.StateActive}}
	tlsDir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatalf("mkdir tls: %v", err)
	}
	writeAPITestCertificate(t, tlsDir, "example.com")
	resolver, err := inbound.NewTLSResolver(tlsDir)
	if err != nil {
		t.Fatalf("NewTLSResolver: %v", err)
	}
	inboundService, err := inbound.NewService(inbound.ServiceConfig{
		DB: db, Repo: inbound.NewRepository(db), Coordinator: coordination.NewCoordinator(db),
		Gate: deployment.NewRepository(db), TLS: resolver,
	})
	if err != nil {
		t.Fatalf("inbound.NewService: %v", err)
	}
	drafts, err := config.NewDraftService(config.DraftServiceConfig{
		DB: db, Validator: &apiDraftValidator{valid: true}, TLS: apiTLSPair{}, Keyring: keyring,
	})
	if err != nil {
		t.Fatalf("config.NewDraftService: %v", err)
	}
	rollbacker := &fakeRollbacker{dep: &deployment.Deployment{
		ID: "rollback-1", NodeID: "node-1", CandidateRevisionID: "rev-1", State: deployment.StateActive,
	}}
	operator := &fakeOperator{reconcile: &user.ReconcileReport{NodeID: "node-1"}}
	auditsRepo := audit.NewRepository(db, secret.NewRedactor())
	agentCA, err := control.LoadOrCreateCA(context.Background(), db, keyring, time.Now)
	if err != nil {
		t.Fatalf("control.LoadOrCreateCA: %v", err)
	}
	controlNodes, err := control.NewNodeService(db, time.Now)
	if err != nil {
		t.Fatalf("control.NewNodeService: %v", err)
	}
	enrollment, err := control.NewEnrollmentService(db, agentCA, key, time.Now)
	if err != nil {
		t.Fatalf("control.NewEnrollmentService: %v", err)
	}
	agentCommands, err := control.NewCommandService(db, keyring, nil, time.Now)
	if err != nil {
		t.Fatalf("control.NewCommandService: %v", err)
	}
	remoteService, err := control.NewRemoteService(control.RemoteConfig{
		DB: db, Nodes: controlNodes, Commands: agentCommands, Users: userRepo,
		Renderer: xray.NewRenderer(), Coordinator: coordination.NewCoordinator(db),
		Dir: filepath.Join(t.TempDir(), "remote"), Now: time.Now,
	})
	if err != nil {
		t.Fatalf("control.NewRemoteService: %v", err)
	}
	effective := &apiEffectiveConfig{doc: &config.EffectiveDocument{
		Content: []byte(`{"api":{"tag":"api"},"inbounds":[]}`), EditableContent: []byte(`{}`),
		DesiredSHA256: "desired-sha", AppliedSHA256: "applied-sha",
		Protected: []config.ProtectedRange{{Path: "/api"}, {Path: "/inbounds"}},
	}}
	configApply := newAPIConfigApply()
	diagnosticService, err := diagnostic.NewService(diagnostic.ServiceConfig{
		DB: db, Stats: apiStatsProbe{},
	})
	if err != nil {
		t.Fatalf("diagnostic.NewService: %v", err)
	}
	webhookStore, err := monitoring.NewWebhookStore(db, keyring)
	if err != nil {
		t.Fatalf("monitoring.NewWebhookStore: %v", err)
	}
	monitorService, err := monitoring.NewService(monitoring.ServiceConfig{
		DB: db, Webhooks: webhookStore, Deliveries: monitoring.NewDeliveryQueue(db), Audits: auditsRepo,
	})
	if err != nil {
		t.Fatalf("monitoring.NewService: %v", err)
	}
	policyService, err := policy.NewService(policy.ServiceConfig{
		Repo:      policy.NewRepository(db, time.Now),
		Cycles:    traffic.NewCycleService(traffic.NewRepository(db)),
		Suspender: apiUserSuspender{users: userService}, Audits: auditsRepo,
	})
	if err != nil {
		t.Fatalf("policy.NewService: %v", err)
	}
	system := &fakeSystem{status: &operations.SystemStatus{NodeID: "node-1"}}
	engine, err := NewRouter(RouterConfig{
		DB:    db,
		Users: userService, UserQuery: userRepo, Traffic: traffic.NewRepository(db),
		Store: store, Nodes: nodes.NewRepository(db), NodeMutations: nodes.NewRepository(db),
		Subscriptions: subscriptionService, Policies: policyService,
		Monitor: monitorService, Webhooks: webhookStore, Diagnostics: diagnosticService,
		ControlNodes: controlNodes, ControlEnrollment: enrollment, Commands: agentCommands,
		Remote:          remoteService,
		EffectiveConfig: effective, ConfigApplies: configApply,
		Deployer: deployer, DeploymentQuery: deployment.NewRepository(db),
		Inbounds: inboundService, InboundQuery: inbound.NewRepository(db),
		Drafts: drafts, Rollbacker: rollbacker,
		Operations: operator, System: system,
		Admins: adminRepo, Sessions: sessions, Limiter: auth.NewLoginLimiter(5, time.Minute),
		Readiness: readiness, Audits: auditsRepo,
		AllowInsecureCookies: true,
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return &apiEnv{db: db, engine: engine, userRepo: userRepo, readiness: readiness,
		deployer: deployer, inboundSvc: inboundService, tlsDir: tlsDir, store: store,
		drafts: drafts, rollbacker: rollbacker, operator: operator, system: system,
		monitor: monitorService, webhooks: webhookStore, diagnostics: diagnosticService,
		controlNodes: controlNodes, enrollment: enrollment, commands: agentCommands,
		effective: effective, configApply: configApply,
		adminRepo: adminRepo, adminName: username, password: password}
}

// writeAPITestCertificate creates a throwaway pair for inbound API tests.
func writeAPITestCertificate(t *testing.T, dir, name string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{name},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
}

type loginResult struct {
	cookie     *http.Cookie
	csrf       string
	csrfCookie *http.Cookie
}

func (e *apiEnv) login(t *testing.T) loginResult {
	t.Helper()
	return e.loginAs(t, e.adminName, e.password)
}

func (e *apiEnv) loginAs(t *testing.T, username, password string) loginResult {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	response := e.do(t, http.MethodPost, "/api/v1/auth/login", body, nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", response.Code, response.Body.String())
	}
	var parsed struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("parse login response: %v", err)
	}
	var sessionCookie, csrfCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		switch cookie.Name {
		case auth.DefaultSessionCookieName:
			sessionCookie = cookie
		case auth.DefaultSessionCookieName + "_csrf":
			csrfCookie = cookie
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly {
		t.Fatalf("login did not set an HttpOnly session cookie: %v", response.Result().Cookies())
	}
	if csrfCookie == nil || csrfCookie.HttpOnly || csrfCookie.Value != parsed.CSRFToken {
		t.Fatalf("login did not set a readable CSRF cookie: %v", response.Result().Cookies())
	}
	return loginResult{cookie: sessionCookie, csrf: parsed.CSRFToken, csrfCookie: csrfCookie}
}

func TestCSRFCookieRestoresMutationCapabilityAfterReload(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if login.csrfCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("csrf cookie SameSite = %v, want Strict", login.csrfCookie.SameSite)
	}
	// Simulate a reloaded tab: only cookies survive, no sessionStorage.
	response := e.do(t, http.MethodPost, "/api/v1/runtime/reconcile",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrfCookie.Value)
	if response.Code == http.StatusForbidden || response.Code == http.StatusUnauthorized {
		t.Fatalf("reconcile with cookie CSRF status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestLogoutClearsSessionAndCSRFCookies(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	response := e.do(t, http.MethodPost, "/api/v1/auth/logout", nil, login.cookie, login.csrf)
	if response.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, body = %s", response.Code, response.Body.String())
	}
	cleared := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			cleared[cookie.Name] = true
		}
	}
	if !cleared[auth.DefaultSessionCookieName] || !cleared[auth.DefaultSessionCookieName+"_csrf"] {
		t.Fatalf("logout cookies = %v, want both session and csrf cleared", response.Result().Cookies())
	}
	if response := e.do(t, http.MethodGet, "/api/v1/users", nil, login.cookie, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout status = %d, want 401", response.Code)
	}
}

func (e *apiEnv) do(t *testing.T, method, path string, body []byte, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response := httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	return response
}

func TestLoginRejectsBadCredentialsAndAudits(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if login.csrf == "" {
		t.Fatal("login returned no CSRF token")
	}
	bad, _ := json.Marshal(map[string]string{"username": e.adminName, "password": "wrong password value"})
	response := e.do(t, http.MethodPost, "/api/v1/auth/login", bad, nil, "")
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d, want 401", response.Code)
	}
	var failures int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action = 'admin.login' AND outcome = 'FAILURE'`).Scan(&failures); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if failures == 0 {
		t.Fatal("a failed login left no audit record")
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	e := newAPIEnv(t)
	// Replace the limiter with a tight one through a fresh router is not
	// possible after construction; the API env uses 5/minute, so six
	// attempts with the same username hit the limit.
	bad, _ := json.Marshal(map[string]string{"username": e.adminName, "password": "wrong password value"})
	var last int
	for i := 0; i < 6; i++ {
		last = e.do(t, http.MethodPost, "/api/v1/auth/login", bad, nil, "").Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("sixth attempt status = %d, want 429", last)
	}
}

func TestProtectedEndpointsRequireSessionAndCSRF(t *testing.T) {
	e := newAPIEnv(t)
	if response := e.do(t, http.MethodGet, "/api/v1/users", nil, nil, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status = %d, want 401", response.Code)
	}
	login := e.login(t)
	body, _ := json.Marshal(map[string]string{"node_id": "node-1", "inbound_id": "ib-1", "display_name": "bob", "protocol": "TROJAN", "secret": "bob-secret-value"})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "csrf-test")
	request.AddCookie(login.cookie)
	response := httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/users", nil, login.cookie, ""); response.Code != http.StatusOK {
		t.Fatalf("authenticated GET status = %d, want 200", response.Code)
	}
}

func TestReplaceUserInboundsRequiresAuthorizationAndReturnsOperations(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	var userID string
	if err := e.db.QueryRow(`SELECT user_id FROM user_credentials LIMIT 1`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"node_id":"node-1","inbound_ids":[]}`)
	if response := e.do(t, http.MethodPut, "/api/v2/users/"+userID+"/inbounds", body, login.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("without CSRF status = %d, want 403: %s", response.Code, response.Body.String())
	}
	response := e.do(t, http.MethodPut, "/api/v2/users/"+userID+"/inbounds", body, login.cookie, login.csrf)
	if response.Code != http.StatusAccepted {
		t.Fatalf("replace status = %d, want 202: %s", response.Code, response.Body.String())
	}
	var parsed struct {
		Operations []operationDTO `json:"operations"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Operations) != 1 || parsed.Operations[0].Kind != string(user.OperationKindRemove) {
		t.Fatalf("operations = %+v, want one REMOVE", parsed.Operations)
	}
}

func TestReplaceUserInboundsRejectsUnknownFieldsAndCrossNodeInbound(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	var userID string
	if err := e.db.QueryRow(`SELECT user_id FROM user_credentials LIMIT 1`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"node_id":"node-1","inbound_ids":[],"secret":"must-not-be-accepted"}`)
	if response := e.do(t, http.MethodPut, "/api/v2/users/"+userID+"/inbounds", bad, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400: %s", response.Code, response.Body.String())
	}
	if _, err := e.db.Exec(`INSERT INTO nodes (id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		VALUES ('node-2','node-2','xray','127.0.0.1:10086','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-2','node-2','other','trojan',1,'0.0.0.0',8444,'{}','{}',0,0)`); err != nil {
		t.Fatal(err)
	}
	cross := []byte(`{"node_id":"node-1","inbound_ids":["ib-2"]}`)
	if response := e.do(t, http.MethodPut, "/api/v2/users/"+userID+"/inbounds", cross, login.cookie, login.csrf); response.Code != http.StatusNotFound {
		t.Fatalf("cross-node status = %d, want 404: %s", response.Code, response.Body.String())
	}
}

func TestUsersListNeverClaimsInSyncWithoutRuntime(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.db.Exec(`UPDATE user_credentials SET sync_state='IN_SYNC', credential_verified='UNVERIFIABLE'`); err != nil {
		t.Fatalf("update credential: %v", err)
	}
	e.readiness.set(false, "the core process is not running")
	login := e.login(t)
	response := e.do(t, http.MethodGet, "/api/v1/users", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET users status = %d", response.Code)
	}
	var parsed struct {
		RuntimeAvailable bool `json:"runtime_available"`
		Users            []struct {
			Credentials []struct {
				SyncState       string `json:"sync_state"`
				StoredSyncState string `json:"stored_sync_state"`
				Verified        string `json:"credential_verified"`
			} `json:"credentials"`
		} `json:"users"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("parse users: %v", err)
	}
	if parsed.RuntimeAvailable {
		t.Fatal("runtime_available is true while readiness is false")
	}
	if len(parsed.Users) == 0 || len(parsed.Users[0].Credentials) == 0 {
		t.Fatal("the user list is empty")
	}
	credential := parsed.Users[0].Credentials[0]
	if credential.SyncState == "IN_SYNC" {
		t.Fatal("the API reported IN_SYNC without a runtime observation")
	}
	if credential.StoredSyncState != "IN_SYNC" || credential.SyncState != "UNKNOWN" {
		t.Fatalf("credential = %+v, want UNKNOWN with stored IN_SYNC", credential)
	}
	if credential.Verified != "UNVERIFIABLE" {
		t.Fatalf("credential_verified = %q, want UNVERIFIABLE (never inferred)", credential.Verified)
	}

	e.readiness.set(true, "")
	response = e.do(t, http.MethodGet, "/api/v1/users", nil, login.cookie, "")
	parsed = struct {
		RuntimeAvailable bool `json:"runtime_available"`
		Users            []struct {
			Credentials []struct {
				SyncState       string `json:"sync_state"`
				StoredSyncState string `json:"stored_sync_state"`
				Verified        string `json:"credential_verified"`
			} `json:"credentials"`
		} `json:"users"`
	}{}
	if err := json.Unmarshal(response.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("parse users: %v", err)
	}
	if parsed.Users[0].Credentials[0].SyncState != "IN_SYNC" {
		t.Fatalf("sync state = %q with runtime available, want the stored IN_SYNC", parsed.Users[0].Credentials[0].SyncState)
	}
}

func TestCreateUserRejectsSmuggledFieldsAndRequiresIdempotency(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	smuggled := []byte(`{"node_id":"node-1","inbound_id":"ib-1","display_name":"bob","protocol":"TROJAN","secret":"bob-secret-value","systemd_unit":"ssh.service"}`)
	response := e.do(t, http.MethodPost, "/api/v1/users", smuggled, login.cookie, login.csrf)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("smuggled-field status = %d, want 400", response.Code)
	}
	// The control plane generates the protocol credential when the console
	// omits it. It is not the user's login password and must not be requested
	// by the add-user form.
	valid := []byte(`{"node_id":"node-1","inbound_id":"ib-1","display_name":"bob","username":"bob","protocol":"TROJAN"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(valid))
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(login.cookie)
	request.Header.Set("X-CSRF-Token", login.csrf)
	response = httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("missing idempotency status = %d, want 400", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(valid))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "api-create-1")
	request.AddCookie(login.cookie)
	request.Header.Set("X-CSRF-Token", login.csrf)
	response = httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "bob-secret-value") {
		t.Fatal("the create response leaks the credential")
	}
	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='user.create' ORDER BY created_at_ms DESC LIMIT 1`).Scan(&auditDetails); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(auditDetails, "bob-secret-value") {
		t.Fatalf("the audit record leaks the credential: %s", auditDetails)
	}

	first := response.Body.String()
	request = httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(valid))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "api-create-1")
	request.AddCookie(login.cookie)
	request.Header.Set("X-CSRF-Token", login.csrf)
	response = httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("replay status = %d", response.Code)
	}
	if response.Body.String() != first {
		t.Fatalf("replay returned a different operation:\n%s\n%s", first, response.Body.String())
	}
}

func TestArchiveUserWithoutProxyCredentials(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if _, err := e.db.Exec(`INSERT INTO users
		(id, display_name, username, password_hash, role, login_enabled, status, created_at_ms, updated_at_ms)
		VALUES ('account-only-user','Account only','account-only','unused','USER',1,'ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert account-only user: %v", err)
	}

	response := e.do(t, http.MethodDelete, "/api/v1/users/account-only-user", nil, login.cookie, login.csrf)
	if response.Code != http.StatusNoContent {
		t.Fatalf("archive account-only user status = %d, body = %s", response.Code, response.Body.String())
	}
	var archivedAt sql.NullInt64
	var loginEnabled int
	if err := e.db.QueryRow(`SELECT archived_at_ms,login_enabled FROM users WHERE id='account-only-user'`).Scan(&archivedAt, &loginEnabled); err != nil {
		t.Fatalf("read archived user: %v", err)
	}
	if !archivedAt.Valid || loginEnabled != 0 {
		t.Fatalf("archived_at_ms=%v login_enabled=%d, want archived and login disabled", archivedAt, loginEnabled)
	}

	create := []byte(`{"node_id":"node-1","inbound_id":"ib-1","display_name":"Replacement","username":"account-only","protocol":"TROJAN"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(create))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "recreate-archived-username")
	request.Header.Set("X-CSRF-Token", login.csrf)
	request.AddCookie(login.cookie)
	response = httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("recreate archived username status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestDeployRejectsSmuggledFieldsAndDelegates(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	smuggled := []byte(`{"node_id":"node-1","expected_active_hash":"hash","grpc_endpoint":"10.0.0.1:10085"}`)
	if response := e.do(t, http.MethodPost, "/api/v1/config/deploy", smuggled, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("smuggled deploy status = %d, want 400", response.Code)
	}
	valid := []byte(`{"node_id":"node-1","expected_active_hash":"hash-1"}`)
	response := e.do(t, http.MethodPost, "/api/v1/config/deploy", valid, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("deploy status = %d, body = %s", response.Code, response.Body.String())
	}
	if e.deployer.req.NodeID != "node-1" || e.deployer.req.ExpectedActiveHash != "hash-1" {
		t.Fatalf("deployer request = %+v", e.deployer.req)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action='config.deploy'`).Scan(&audits); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if audits != 1 {
		t.Fatalf("%d deploy audit records, want 1", audits)
	}
}

func TestHealthAndRuntimeAreTruthful(t *testing.T) {
	e := newAPIEnv(t)
	if response := e.do(t, http.MethodGet, "/health/live", nil, nil, ""); response.Code != http.StatusOK {
		t.Fatalf("live status = %d, want 200", response.Code)
	}
	e.readiness.set(false, "the core process is not running")
	response := e.do(t, http.MethodGet, "/health/ready", nil, nil, "")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready status = %d, want 503", response.Code)
	}
	login := e.login(t)
	response = e.do(t, http.MethodGet, "/api/v1/runtime?node_id=node-1", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("runtime status = %d", response.Code)
	}
	var parsed map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("parse runtime: %v", err)
	}
	if parsed["runtime_available"] != false {
		t.Fatalf("runtime_available = %v, want false", parsed["runtime_available"])
	}
	if _, ok := parsed["epochs"]; !ok {
		t.Fatal("the runtime response carries no epochs")
	}
	if _, ok := parsed["gaps"]; !ok {
		t.Fatal("the runtime response carries no gaps")
	}
}

type fakeController struct{ running bool }

func (c *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	if c.running {
		return core.ProcessStatus{Running: true, PID: 4242}, nil
	}
	return core.ProcessStatus{}, nil
}
func (c *fakeController) Restart(context.Context) error { return nil }

type fakeVersion struct {
	version string
	err     error
}

func (v *fakeVersion) CoreVersion(context.Context) (string, error) { return v.version, v.err }

type fakeStats struct{ err error }

func (s *fakeStats) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{}, s.err
}

func TestComponentReadinessFailsClosed(t *testing.T) {
	healthy := &ComponentReadiness{
		Controller: &fakeController{running: true},
		Version:    &fakeVersion{version: "26.10.21"},
		Stats:      &fakeStats{},
	}
	if ready, reason := healthy.Ready(context.Background()); !ready {
		t.Fatalf("healthy readiness = false: %s", reason)
	}
	if ready, _ := (&ComponentReadiness{Controller: &fakeController{}, Version: &fakeVersion{version: "26.10.21"}, Stats: &fakeStats{}}).Ready(context.Background()); ready {
		t.Fatal("readiness is true with a stopped process")
	}
	if ready, _ := (&ComponentReadiness{Controller: &fakeController{running: true}, Version: &fakeVersion{version: "25.1.0"}, Stats: &fakeStats{}}).Ready(context.Background()); ready {
		t.Fatal("readiness is true with an unallowed version")
	}
	if ready, _ := (&ComponentReadiness{Controller: &fakeController{running: true}, Version: &fakeVersion{err: errors.New("unobservable")}, Stats: &fakeStats{}}).Ready(context.Background()); ready {
		t.Fatal("readiness is true with an unobservable version")
	}
	if ready, _ := (&ComponentReadiness{Controller: &fakeController{running: true}, Version: &fakeVersion{version: "26.10.21"}, Stats: &fakeStats{err: errors.New("down")}}).Ready(context.Background()); ready {
		t.Fatal("readiness is true with an unavailable StatsService")
	}
}

type noopUsers struct{}

func (noopUsers) Create(context.Context, user.CreateRequest) (*user.Operation, error) {
	return nil, errors.New("not used")
}
func (noopUsers) ReplaceInbounds(context.Context, string, string, []string) ([]*user.Operation, error) {
	return nil, nil
}
func (noopUsers) Suspend(context.Context, string) ([]*user.Operation, error) { return nil, nil }
func (noopUsers) Resume(context.Context, string) ([]*user.Operation, error)  { return nil, nil }
func (noopUsers) Revoke(context.Context, string, user.RevokeMode) ([]*user.Operation, error) {
	return nil, nil
}
func (noopUsers) Rotate(context.Context, string, string) ([]*user.Operation, error) {
	return nil, nil
}

type noopDeployer struct{}

func (noopDeployer) Publish(context.Context, deployment.Request) (*deployment.Deployment, error) {
	return nil, nil
}

func TestNewRouterRejectsInsecureSessionCookies(t *testing.T) {
	db := testDB(t)
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	adminRepo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		t.Fatalf("NewAdminRepository: %v", err)
	}
	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessions, err := auth.NewSessionManager(db, auth.SessionConfig{TTL: time.Hour, Secure: false})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	_, err = NewRouter(RouterConfig{
		Users: noopUsers{}, UserQuery: user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key}),
		Traffic: traffic.NewRepository(db), Store: store, Deployer: noopDeployer{},
		DeploymentQuery: deployment.NewRepository(db), Admins: adminRepo, Sessions: sessions,
		Limiter: auth.NewLoginLimiter(5, time.Minute), Readiness: &fakeReadiness{},
	})
	if err == nil {
		t.Fatal("NewRouter accepted a non-Secure session cookie")
	}
}

func TestLogoutRevokesTheServerSession(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if response := e.do(t, http.MethodPost, "/api/v1/auth/logout", nil, login.cookie, login.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/auth/me", nil, login.cookie, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout status = %d, want 401", response.Code)
	}
}

func TestLoginRateLimitIgnoresForwardedFor(t *testing.T) {
	e := newAPIEnv(t)
	bad, _ := json.Marshal(map[string]string{"username": e.adminName, "password": "wrong password value"})
	var last int
	for i := 0; i < 6; i++ {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(bad))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('1'+i)))
		response := httptest.NewRecorder()
		e.engine.ServeHTTP(response, request)
		last = response.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For bypassed the limit: last status = %d", last)
	}
}

func TestReadinessFalseDoesNotMutateStoredSyncState(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.db.Exec(`UPDATE user_credentials SET sync_state='IN_SYNC'`); err != nil {
		t.Fatalf("update credential: %v", err)
	}
	e.readiness.set(false, "the core process is not running")
	login := e.login(t)
	if response := e.do(t, http.MethodGet, "/api/v1/users", nil, login.cookie, ""); response.Code != http.StatusOK {
		t.Fatalf("users status = %d", response.Code)
	}
	var stored string
	if err := e.db.QueryRow(`SELECT sync_state FROM user_credentials LIMIT 1`).Scan(&stored); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if stored != "IN_SYNC" {
		t.Fatalf("stored sync_state = %s; a readiness downgrade must not mutate the database", stored)
	}
}

func TestManagementEndpointsStayAvailableWhileTheCoreIsDown(t *testing.T) {
	e := newAPIEnv(t)
	e.readiness.set(false, "the core process is not running")
	login := e.login(t)
	for _, path := range []string{
		"/api/v1/inbounds",
		"/api/v1/config/revisions?node_id=node-1",
		"/api/v1/deployments?node_id=node-1",
		"/api/v1/runtime?node_id=node-1",
	} {
		if response := e.do(t, http.MethodGet, path, nil, login.cookie, ""); response.Code != http.StatusOK {
			t.Fatalf("%s status = %d while the core is down, want 200", path, response.Code)
		}
	}
}

func TestErrorResponsesDoNotLeakTokens(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	body := []byte(`{"node_id":"node-1","inbound_id":"ib-1","display_name":"bob","protocol":"TROJAN","secret":"bob-secret-value"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "leak-test")
	request.AddCookie(login.cookie)
	request.Header.Set("X-CSRF-Token", "wrong-csrf-value")
	response := httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.Code)
	}
	responseBody := response.Body.String()
	for _, secret := range []string{login.cookie.Value, login.csrf, "wrong-csrf-value"} {
		if strings.Contains(responseBody, secret) {
			t.Fatalf("the error response leaks a token: %s", responseBody)
		}
	}
}

// apiUserSuspender adapts the user service for policy tests.
type apiUserSuspender struct {
	users *user.Service
}

func (s apiUserSuspender) Suspend(ctx context.Context, userID string) error {
	_, err := s.users.Suspend(ctx, userID)
	return err
}

// apiStatsProbe is a successful fixed Xray API probe for tests.
type apiStatsProbe struct{}

func (apiStatsProbe) Probe(context.Context) error { return nil }
