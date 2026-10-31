package deployment

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/health"
	"netdock/internal/secret"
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

const contentA = `{"inbounds":[{"tag":"trojan-tls","listen":"0.0.0.0","port":8443,"settings":{"clients":[{"email":"nd:a"}]}}]}`
const contentB = `{"inbounds":[{"tag":"trojan-tls","listen":"0.0.0.0","port":8443,"settings":{"clients":[{"email":"nd:a"},{"email":"nd:b"}]}}]}`
const contentC = `{"inbounds":[{"tag":"trojan-tls","listen":"0.0.0.0","port":8445,"settings":{"clients":[{"email":"nd:a"}]}}]}`

type fakeRenderer struct {
	mu      sync.Mutex
	content string
}

func (r *fakeRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return core.RenderedConfig{Content: []byte(r.content), Digest: sha256Hex([]byte(r.content))}, nil
}

func (r *fakeRenderer) set(content string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.content = content
}

type fakeValidator struct{ valid bool }

func (v *fakeValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	if v.valid {
		return core.ValidationReport{Valid: true}, nil
	}
	return core.ValidationReport{Valid: false, Errors: []string{"bad configuration"}}, nil
}

type fakeHealth struct {
	mu      sync.Mutex
	reports []health.HealthReport
}

func (h *fakeHealth) Check(context.Context, health.DeploymentContext) health.HealthReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.reports) == 0 {
		return health.HealthReport{Healthy: true, Results: []health.CheckResult{{Name: "process", Passed: true}}}
	}
	report := h.reports[0]
	h.reports = h.reports[1:]
	return report
}

func (h *fakeHealth) push(reports ...health.HealthReport) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reports = append(h.reports, reports...)
}

func healthy() health.HealthReport {
	return health.HealthReport{Healthy: true, Results: []health.CheckResult{{Name: "process", Passed: true}}}
}

func unhealthy() health.HealthReport {
	return health.HealthReport{Healthy: false, Results: []health.CheckResult{{Name: "process", Passed: false}}}
}

type fakeController struct {
	mu       sync.Mutex
	restarts int
	err      error
}

func (c *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true, PID: 4242}, nil
}

func (c *fakeController) Restart(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restarts++
	return c.err
}

func (c *fakeController) restartCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restarts
}

type fakeIdentity struct{ identity core.CoreProcessIdentity }

func (p *fakeIdentity) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return p.identity, nil
}

type fakeEpochs struct {
	mu     sync.Mutex
	epochs int
}

func (e *fakeEpochs) Observe(context.Context, string, core.CoreProcessIdentity, bool, bool) (*traffic.Epoch, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.epochs++
	return &traffic.Epoch{ID: "epoch"}, nil
}

type env struct {
	db          *sql.DB
	store       *config.Store
	repo        *Repository
	coord       *coordination.Coordinator
	service     *Service
	renderer    *fakeRenderer
	health      *fakeHealth
	ctl         *fakeController
	users       *user.Repository
	audits      *audit.Repository
	validator   *fakeValidator
	userService *user.Service
}

func newEnv(t *testing.T) *env {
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
	users := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	userService, err := user.NewService(user.ServiceConfig{
		DB: db, Repo: users, Coordinator: coordination.NewCoordinator(db),
		Gate: NewRepository(db), Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("user.NewService: %v", err)
	}
	if _, err := userService.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice", Protocol: core.ProtocolTrojan,
		Secret: "deployment-test-secret", IdempotencyKey: "deploy-setup-1",
	}); err != nil {
		t.Fatalf("create desired user: %v", err)
	}

	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	renderer := &fakeRenderer{content: contentA}
	validator := &fakeValidator{valid: true}
	fakeHealthChecker := &fakeHealth{}
	ctl := &fakeController{}
	audits := audit.NewRepository(db, secret.NewRedactor())
	service, err := NewService(ServiceConfig{
		DB: db, Store: store, Renderer: renderer, Validator: validator,
		Coordinator: coordination.NewCoordinator(db), Users: users,
		Health: fakeHealthChecker, Controller: ctl,
		Identity: &fakeIdentity{identity: core.CoreProcessIdentity{PID: 4242, BootID: "boot", StartTicks: 1, StartedAt: time.Unix(1, 0)}},
		Epochs:   &fakeEpochs{}, Audits: audits, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return &env{db: db, store: store, repo: service.repo, coord: coordination.NewCoordinator(db),
		service: service, renderer: renderer, health: fakeHealthChecker, ctl: ctl,
		users: users, audits: audits, validator: validator, userService: userService}
}

func (e *env) bumpGeneration(t *testing.T) {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE nodes SET desired_generation = desired_generation + 1 WHERE id='node-1'`); err != nil {
		t.Fatalf("bump generation: %v", err)
	}
}

func (e *env) activeContent(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(e.store.ActivePath("node-1"))
	if err != nil {
		t.Fatalf("read active file: %v", err)
	}
	return string(content)
}

func TestPublishActivatesTheCandidate(t *testing.T) {
	e := newEnv(t)
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE", dep.State)
	}
	if e.activeContent(t) != contentA {
		t.Fatalf("active content = %q, want the candidate", e.activeContent(t))
	}
	revision, err := e.store.FindRevision(context.Background(), dep.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision: %v", err)
	}
	if revision.State != config.StateActive {
		t.Fatalf("revision state = %s, want ACTIVE", revision.State)
	}
	if e.ctl.restartCount() != 1 {
		t.Fatalf("restarts = %d, want 1", e.ctl.restartCount())
	}
	var checks int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM deployment_checks WHERE deployment_id = ?`, dep.ID).Scan(&checks); err != nil {
		t.Fatalf("count checks: %v", err)
	}
	if checks == 0 {
		t.Fatal("no deployment checks were recorded")
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action = 'deployment.publish'`).Scan(&audits); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if audits != 1 {
		t.Fatalf("%d publish audit records, want 1", audits)
	}
}

func TestPublishRejectsAnInvalidCandidate(t *testing.T) {
	e := newEnv(t)
	e.validator.valid = false
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if !errors.Is(err, config.ErrValidationFailed) {
		t.Fatalf("Publish error = %v, want %v", err, config.ErrValidationFailed)
	}
	if dep.State != StateRejected {
		t.Fatalf("state = %s, want REJECTED", dep.State)
	}
	if e.ctl.restartCount() != 0 {
		t.Fatal("an invalid candidate triggered a restart")
	}
	if _, err := os.Stat(e.store.ActivePath("node-1")); !os.IsNotExist(err) {
		t.Fatal("an invalid candidate published an active file")
	}
	revision, err := e.store.FindRevision(context.Background(), dep.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision: %v", err)
	}
	if revision.State != config.StateRejected {
		t.Fatalf("revision state = %s, want REJECTED", revision.State)
	}
}

func TestPublishRejectsAStaleActiveHash(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	e.bumpGeneration(t)
	_, err := e.service.Publish(context.Background(), Request{NodeID: "node-1", ExpectedActiveHash: "stale-hash"})
	if !errors.Is(err, ErrActiveHashMismatch) {
		t.Fatalf("Publish error = %v, want %v", err, ErrActiveHashMismatch)
	}
	var count int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM deployments`).Scan(&count); err != nil {
		t.Fatalf("count deployments: %v", err)
	}
	if count != 1 {
		t.Fatalf("%d deployments, want only the first", count)
	}
}

func TestPublishRollsBackOnHealthFailure(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	e.bumpGeneration(t)
	e.renderer.set(contentB)
	e.health.push(unhealthy(), healthy())

	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish succeeded despite the health failure")
	}
	if dep.State != StateRolledBack {
		t.Fatalf("state = %s, want ROLLED_BACK", dep.State)
	}
	if got := e.activeContent(t); got != contentA {
		t.Fatalf("active content = %q, want the previous revision restored", got)
	}
	if e.ctl.restartCount() != 3 { // publish restart, rollback restart; plus the first publish
		t.Fatalf("restarts = %d, want 3", e.ctl.restartCount())
	}
	var rollbackAudits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action = 'deployment.rollback'`).Scan(&rollbackAudits); err != nil {
		t.Fatalf("count rollback audits: %v", err)
	}
	if rollbackAudits != 1 {
		t.Fatalf("%d rollback audit records, want 1", rollbackAudits)
	}
}

func TestPublishDegradesWithoutAPreviousRevision(t *testing.T) {
	e := newEnv(t)
	e.health.push(unhealthy())
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish succeeded despite the health failure")
	}
	if dep.State != StateDegraded {
		t.Fatalf("state = %s, want DEGRADED", dep.State)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action = 'deployment.degraded'`).Scan(&audits); err != nil {
		t.Fatalf("count degraded audits: %v", err)
	}
	if audits != 1 {
		t.Fatalf("%d degraded audit records, want 1", audits)
	}
}

func TestRollbackRefusesATamperedPreviousRevision(t *testing.T) {
	e := newEnv(t)
	first, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	previous, err := e.store.FindRevision(context.Background(), first.CandidateRevisionID)
	if err != nil {
		t.Fatalf("FindRevision: %v", err)
	}
	if err := os.WriteFile(previous.ContentPath, []byte("tampered"), 0o600); err != nil {
		t.Fatalf("tamper revision: %v", err)
	}
	e.bumpGeneration(t)
	e.renderer.set(contentB)
	e.health.push(unhealthy())

	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish succeeded despite the health failure")
	}
	if dep.State != StateDegraded {
		t.Fatalf("state = %s, want DEGRADED", dep.State)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active content = %q, want the candidate left (never overwritten with an unverified file)", got)
	}
}

func TestRestartTimeoutIsResolvedByObservation(t *testing.T) {
	e := newEnv(t)
	e.ctl.err = core.NewError(core.ErrDeadlineExceeded, "Restart", "timed out")
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE decided by the health observation", dep.State)
	}
	var status string
	if err := e.db.QueryRow(`SELECT status FROM deployment_checks WHERE check_type='restart'`).Scan(&status); err != nil {
		t.Fatalf("read restart check: %v", err)
	}
	if status != "SKIP" {
		t.Fatalf("restart check status = %s, want SKIP for the unknown outcome", status)
	}
}

func TestStaleLeaseCannotActivateARelease(t *testing.T) {
	e := newEnv(t)
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "stale", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	generation, err := e.users.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRelease, Content: []byte(contentA),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000, lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id='node-1'`); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	if _, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "takeover", time.Minute); err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if _, _, err := e.store.ActivatePreparedRevision(context.Background(), lease, revision.ID, prepared); !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("activation error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	if _, err := os.Stat(e.store.ActivePath("node-1")); !os.IsNotExist(err) {
		t.Fatal("a stale lease published the active file")
	}
}

func TestGenerationChangeRejectsBeforeTheActiveFileChanges(t *testing.T) {
	e := newEnv(t)
	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerDeployment, "worker", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	generation, err := e.users.Generation(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRelease, Content: []byte(contentA),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := e.store.InsertPreparedRevision(context.Background(), lease, prepared, config.StateValidated)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	e.bumpGeneration(t)
	if _, _, err := e.store.ActivatePreparedRevision(context.Background(), lease, revision.ID, prepared); !errors.Is(err, coordination.ErrGenerationChanged) {
		t.Fatalf("activation error = %v, want %v", err, coordination.ErrGenerationChanged)
	}
	if _, err := os.Stat(e.store.ActivePath("node-1")); !os.IsNotExist(err) {
		t.Fatal("a stale generation published the active file")
	}
}

func TestPublishAuditNeverCarriesCredentials(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs ORDER BY created_at_ms DESC LIMIT 1`).Scan(&details); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if len(details) == 0 {
		t.Fatal("the audit record has no details")
	}
	if contains(details, "deployment-test-secret") {
		t.Fatalf("the audit record leaks the credential: %s", details)
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// contentFromDesired renders a minimal release body from the actual desired
// runtime keys, so the drift comparison sees real identities.
func (e *env) contentFromDesired(t *testing.T) string {
	t.Helper()
	rows, err := e.db.Query(`SELECT runtime_key FROM user_credentials WHERE desired_present = 1 ORDER BY runtime_key`)
	if err != nil {
		t.Fatalf("read runtime keys: %v", err)
	}
	defer rows.Close()
	clients := ""
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan key: %v", err)
		}
		if clients != "" {
			clients += ","
		}
		clients += `{"email":"` + key + `"}`
	}
	return `{"inbounds":[{"tag":"trojan-tls","listen":"0.0.0.0","port":8443,"settings":{"clients":[` + clients + `]}}]}`
}

// expireLease backdates the node lease so a takeover can proceed.
func (e *env) expireLease(t *testing.T) {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id='node-1'`); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
}

// takeover simulates Worker B: it expires Worker A's lease, bumps the
// desired generation and publishes a new configuration.
func (e *env) takeover(t *testing.T) *Deployment {
	t.Helper()
	if _, err := e.db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id='node-1'`); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	e.bumpGeneration(t)
	e.renderer.set(contentB)
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("takeover Publish: %v", err)
	}
	return dep
}

func (e *env) deploymentState(t *testing.T, id string) State {
	t.Helper()
	var state string
	if err := e.db.QueryRow(`SELECT state FROM deployments WHERE id = ?`, id).Scan(&state); err != nil {
		t.Fatalf("read deployment state: %v", err)
	}
	return State(state)
}

func TestStaleOwnerCannotActivateAfterTakeover(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}

	var stale *Deployment
	var takeErr error
	e.service.afterRestartHook = func() error {
		e.service.afterRestartHook = nil
		stale = nil
		e.expireLease(t)
		if _, takeErr = e.service.Recover(context.Background(), "node-1"); takeErr != nil {
			return nil
		}
		e.bumpGeneration(t)
		e.renderer.set(contentB)
		_, takeErr = e.service.Publish(context.Background(), Request{NodeID: "node-1"})
		return nil
	}
	e.bumpGeneration(t)
	e.renderer.set(contentC)
	_, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if takeErr != nil {
		t.Fatalf("takeover Publish inside hook: %v", takeErr)
	}
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale worker error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active content = %q, want the newer owner's configuration", got)
	}
	var latest string
	if err := e.db.QueryRow(`SELECT state FROM deployments ORDER BY started_at_ms DESC LIMIT 1`).Scan(&latest); err != nil {
		t.Fatalf("read latest deployment: %v", err)
	}
	if latest != "ACTIVE" {
		t.Fatalf("latest deployment state = %s, want the newer owner ACTIVE", latest)
	}
	_ = stale
}

func TestStaleOwnerSkipsRestartAfterTakeover(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	restartsBefore := e.ctl.restartCount()

	e.service.beforeRestartHook = func() error {
		e.service.beforeRestartHook = nil
		e.expireLease(t)
		if _, err := e.service.Recover(context.Background(), "node-1"); err != nil {
			return err
		}
		e.bumpGeneration(t)
		e.renderer.set(contentB)
		if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
			return err
		}
		return nil
	}
	e.bumpGeneration(t)
	e.renderer.set(contentB)
	_, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale worker error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	// The takeover recovery and the takeover publish restart; the stale
	// worker must not have dispatched its own restart.
	if got := e.ctl.restartCount(); got != restartsBefore+2 {
		t.Fatalf("restarts = %d, want %d (the stale worker skipped its restart)", got, restartsBefore+2)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active content = %q, want the takeover configuration", got)
	}
}

func TestTakeoverDuringHealthFailsTheFinalCAS(t *testing.T) {
	e := newEnv(t)
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	e.service.beforeHealthHook = func() error {
		e.service.beforeHealthHook = nil
		e.expireLease(t)
		if _, err := e.service.Recover(context.Background(), "node-1"); err != nil {
			return err
		}
		e.bumpGeneration(t)
		e.renderer.set(contentB)
		if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
			return err
		}
		return nil
	}
	e.bumpGeneration(t)
	e.renderer.set(contentB)
	_, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("stale worker error = %v, want %v", err, coordination.ErrLeaseLost)
	}
	if got := e.activeContent(t); got != contentB {
		t.Fatalf("active content = %q, want the takeover configuration", got)
	}
	var latest string
	if err := e.db.QueryRow(`SELECT state FROM deployments ORDER BY started_at_ms DESC LIMIT 1`).Scan(&latest); err != nil {
		t.Fatalf("read latest deployment: %v", err)
	}
	if latest != "ACTIVE" {
		t.Fatalf("latest deployment state = %s, want the takeover deployment ACTIVE", latest)
	}
}

// fakeRuntimeAdapter is an in-memory RuntimeUserManager for convergence.
type fakeRuntimeAdapter struct {
	mu    sync.Mutex
	users map[string][]core.RuntimeUser
}

func (a *fakeRuntimeAdapter) ListRuntimeUsers(_ context.Context, tag string) ([]core.RuntimeUser, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]core.RuntimeUser(nil), a.users[tag]...), nil
}

func (a *fakeRuntimeAdapter) AddRuntimeUser(_ context.Context, tag string, u core.RuntimeUser) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.users[tag] = append(a.users[tag], u)
	return nil
}

func (a *fakeRuntimeAdapter) RemoveRuntimeUser(_ context.Context, tag, key string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	users := a.users[tag]
	for i := range users {
		if users[i].RuntimeKey == key {
			a.users[tag] = append(users[:i], users[i+1:]...)
			break
		}
	}
	return nil
}

func TestRollbackMarksDesiredDriftAndReconciliationConverges(t *testing.T) {
	e := newEnv(t)
	e.renderer.set(e.contentFromDesired(t))
	if _, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"}); err != nil {
		t.Fatalf("first Publish: %v", err)
	}

	// A second desired user appears after the first release.
	if _, err := e.userService.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob", Protocol: core.ProtocolTrojan,
		Secret: "bob-secret", IdempotencyKey: "bob-1",
	}); err != nil {
		t.Fatalf("create bob: %v", err)
	}
	var bobKey string
	if err := e.db.QueryRow(`SELECT c.runtime_key FROM user_credentials c
		JOIN users u ON u.id = c.user_id WHERE u.display_name = 'bob'`).Scan(&bobKey); err != nil {
		t.Fatalf("read bob key: %v", err)
	}
	e.renderer.set(e.contentFromDesired(t))
	e.health.push(unhealthy(), healthy())

	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish succeeded despite the health failure")
	}
	if dep.State != StateRolledBack {
		t.Fatalf("state = %s, want ROLLED_BACK", dep.State)
	}
	var errorCode string
	if err := e.db.QueryRow(`SELECT COALESCE(error_code,'') FROM deployments WHERE id = ?`, dep.ID).Scan(&errorCode); err != nil {
		t.Fatalf("read error code: %v", err)
	}
	if errorCode != "ROLLED_BACK_WITH_DESIRED_DRIFT" {
		t.Fatalf("error code = %s, want ROLLED_BACK_WITH_DESIRED_DRIFT", errorCode)
	}
	var syncState string
	var observed sql.NullInt64
	if err := e.db.QueryRow(`SELECT sync_state, observed_present FROM user_credentials WHERE runtime_key = ?`, bobKey).Scan(&syncState, &observed); err != nil {
		t.Fatalf("read bob credential: %v", err)
	}
	if syncState != "DRIFTED" || !observed.Valid || observed.Int64 != 0 {
		t.Fatalf("bob = %s/%v, want DRIFTED with observed_present=0", syncState, observed)
	}
	var checks int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM deployment_checks
		WHERE deployment_id = ? AND check_type = 'desired_drift' AND status = 'FAIL'`, dep.ID).Scan(&checks); err != nil {
		t.Fatalf("count drift checks: %v", err)
	}
	if checks != 1 {
		t.Fatalf("%d desired_drift FAIL checks, want 1", checks)
	}

	// The next reconciliation converges the desired users again.
	adapter := &fakeRuntimeAdapter{users: map[string][]core.RuntimeUser{}}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: e.store, Renderer: e.renderer, Validator: e.validator,
		Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}
	reconciler, err := user.NewReconciler(user.ReconcilerConfig{
		DB: e.db, Repo: e.users, Coordinator: e.coord, Gate: e.repo,
		Checkpointer: checkpointer, Adapter: adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	worker, err := user.NewOperationWorker(user.WorkerConfig{
		DB: e.db, Repo: e.users, Coordinator: e.coord, Gate: e.repo,
		Checkpointer: checkpointer, Adapter: adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewOperationWorker: %v", err)
	}
	if _, err := reconciler.ReconcileNode(context.Background(), "node-1"); err != nil {
		t.Fatalf("ReconcileNode: %v", err)
	}
	for i := 0; i < 4; i++ {
		processed, err := worker.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if processed == nil {
			break
		}
	}
	if err := e.db.QueryRow(`SELECT sync_state FROM user_credentials WHERE runtime_key = ?`, bobKey).Scan(&syncState); err != nil {
		t.Fatalf("read bob credential: %v", err)
	}
	if syncState != "IN_SYNC" {
		t.Fatalf("bob sync state = %s after reconciliation, want IN_SYNC", syncState)
	}
}

// TestAssertNodeMutableBlocksOnlyTheLatestDegradedDeployment verifies the
// gate is based on the newest deployment, not on any historical DEGRADED row.
func TestAssertNodeMutableBlocksOnlyTheLatestDegradedDeployment(t *testing.T) {
	e := newEnv(t)
	if err := e.repo.AssertNodeMutable(context.Background(), "node-1"); err != nil {
		t.Fatalf("AssertNodeMutable without deployments: %v", err)
	}
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := e.repo.AssertNodeMutable(context.Background(), "node-1"); err != nil {
		t.Fatalf("AssertNodeMutable after ACTIVE: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE deployments SET state = 'DEGRADED',
		error_code = 'ROLLBACK_HEALTH_FAILED' WHERE id = ?`, dep.ID); err != nil {
		t.Fatalf("mark degraded: %v", err)
	}
	err = e.repo.AssertNodeMutable(context.Background(), "node-1")
	if !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("AssertNodeMutable error = %v, want core.ErrDegraded", err)
	}
	// A newer deployment makes the old DEGRADED row historical: it no longer
	// blocks new mutations.
	if _, err := e.db.Exec(`INSERT INTO deployments
		(id, node_id, candidate_revision_id, fencing_token, state, started_at_ms)
		VALUES ('dep-newer','node-1',?, 0, 'ACTIVE', ?)`,
		dep.CandidateRevisionID, dep.StartedAtMs+1000); err != nil {
		t.Fatalf("insert newer deployment: %v", err)
	}
	if err := e.repo.AssertNodeMutable(context.Background(), "node-1"); err != nil {
		t.Fatalf("AssertNodeMutable with newer ACTIVE: %v", err)
	}
}

// TestPublishIsBlockedByALatestDegradedDeployment covers the API-visible
// protection: no new deployment, revision, restart, or file change.
func TestPublishIsBlockedByALatestDegradedDeployment(t *testing.T) {
	e := newEnv(t)
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE deployments SET state = 'DEGRADED',
		error_code = 'ROLLBACK_HEALTH_FAILED' WHERE id = ?`, dep.ID); err != nil {
		t.Fatalf("mark degraded: %v", err)
	}
	var deploymentsBefore, revisionsBefore int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM deployments`).Scan(&deploymentsBefore); err != nil {
		t.Fatalf("count deployments: %v", err)
	}
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&revisionsBefore); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	activeBefore := e.activeContent(t)
	restartsBefore := e.ctl.restartCount()
	blocked, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if !errors.Is(err, core.ErrDegraded) {
		t.Fatalf("Publish error = %v, want core.ErrDegraded", err)
	}
	if blocked != nil {
		t.Fatalf("blocked publish returned a deployment: %+v", blocked)
	}
	var deploymentsAfter, revisionsAfter int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM deployments`).Scan(&deploymentsAfter)
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&revisionsAfter)
	if deploymentsAfter != deploymentsBefore || revisionsAfter != revisionsBefore {
		t.Fatalf("a blocked publish wrote state: deployments %d->%d revisions %d->%d",
			deploymentsBefore, deploymentsAfter, revisionsBefore, revisionsAfter)
	}
	if e.ctl.restartCount() != restartsBefore {
		t.Fatal("a blocked publish restarted the core")
	}
	if e.activeContent(t) != activeBefore {
		t.Fatal("a blocked publish changed the active file")
	}
}

// TestPublishReconcilesUnderTheDeploymentLease is the regression for the
// real-composition defect: the deployment holds the node mutation lease for
// its whole lifetime, so calling the lease-acquiring ReconcileNode always
// failed with ErrLeaseHeld and every real publish rolled back.
func TestPublishReconcilesUnderTheDeploymentLease(t *testing.T) {
	e := newEnv(t)
	adapter := &fakeRuntimeAdapter{users: map[string][]core.RuntimeUser{}}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: e.store, Renderer: e.renderer, Validator: e.validator,
		Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}
	reconciler, err := user.NewReconciler(user.ReconcilerConfig{
		DB: e.db, Repo: e.users, Coordinator: e.coord, Gate: e.repo,
		Checkpointer: checkpointer, Adapter: adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	service, err := NewService(ServiceConfig{
		DB: e.db, Store: e.store, Renderer: e.renderer, Validator: e.validator,
		Coordinator: e.coord, Users: e.users, Reconciler: reconciler,
		Health: e.health, Controller: e.ctl,
		Identity: &fakeIdentity{identity: core.CoreProcessIdentity{PID: 4242, BootID: "boot", StartTicks: 1, StartedAt: time.Unix(1, 0)}},
		Epochs:   &fakeEpochs{}, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	dep, err := service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish with a real reconciler: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE (error_code=%s)", dep.State, dep.ErrorCode)
	}
}

func transientAPIUnhealthy() health.HealthReport {
	return health.HealthReport{
		Results: []health.CheckResult{
			{Name: "process", Passed: true},
			{Name: "version", Passed: true},
			{Name: "api", Passed: false, Detail: "broken pipe while the new process starts"},
			{Name: "stats", Passed: false, Detail: "broken pipe while the new process starts"},
		},
		Healthy: false,
	}
}

// TestPublishRetriesTransientAPIFailure covers the restart race: the first
// health pass can observe the reconnecting gRPC channel before the new core
// serves it. That is not a configuration failure and must not roll back.
func TestPublishRetriesTransientAPIFailure(t *testing.T) {
	e := newEnv(t)
	e.service.healthRetryInterval = time.Millisecond
	e.service.healthRetryTimeout = 200 * time.Millisecond
	e.health.push(transientAPIUnhealthy(), healthy())
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE after a transient API retry", dep.State)
	}
	if e.ctl.restartCount() != 1 {
		t.Fatalf("restarts = %d, want exactly one controlled restart", e.ctl.restartCount())
	}
}

// TestPublishDoesNotRetryARealFailure proves the retry is narrow: a process
// failure rolls back without waiting for the retry window.
func TestPublishDoesNotRetryARealFailure(t *testing.T) {
	e := newEnv(t)
	e.service.healthRetryInterval = time.Hour
	e.service.healthRetryTimeout = time.Hour
	e.health.push(unhealthy(), healthy())
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish succeeded despite a genuine process failure")
	}
	if dep.State != StateDegraded {
		t.Fatalf("state = %s, want DEGRADED without a retry (no previous revision exists)", dep.State)
	}
}

func canaryOnlyUnhealthy(detail string) health.HealthReport {
	return health.HealthReport{
		Results: []health.CheckResult{
			{Name: "process", Passed: true},
			{Name: "version", Passed: true},
			{Name: "api", Passed: true},
			{Name: "canary", Passed: false, Detail: detail},
		},
		Healthy: false,
	}
}

// TestPublishRetriesACanaryConnectionRace covers a startup race where the
// new process has not finished its TLS listener handshake.
func TestPublishRetriesACanaryConnectionRace(t *testing.T) {
	e := newEnv(t)
	e.service.healthRetryInterval = time.Millisecond
	e.service.healthRetryTimeout = 200 * time.Millisecond
	e.health.push(canaryOnlyUnhealthy("listener 127.0.0.1:8443: dial tcp: connect: connection refused"), healthy())
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if dep.State != StateActive {
		t.Fatalf("state = %s, want ACTIVE after a transient canary race", dep.State)
	}
}

// TestPublishDoesNotRetryACanaryCertificateFailure proves an untrusted
// certificate is a genuine failure, never a transient handshake race.
func TestPublishDoesNotRetryACanaryCertificateFailure(t *testing.T) {
	e := newEnv(t)
	e.service.healthRetryInterval = time.Millisecond
	e.service.healthRetryTimeout = 50 * time.Millisecond
	e.health.push(canaryOnlyUnhealthy("x509: certificate signed by unknown authority"), healthy())
	dep, err := e.service.Publish(context.Background(), Request{NodeID: "node-1"})
	if err == nil {
		t.Fatal("Publish accepted an untrusted certificate")
	}
	if dep.State != StateDegraded {
		t.Fatalf("state = %s, want DEGRADED without a retry (the retry would have consumed the healthy report)", dep.State)
	}
}
