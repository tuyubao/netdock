package policy

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"netdock/internal/audit"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/traffic"
	"netdock/internal/user"

	"github.com/oklog/ulid/v2"
)

type fakeSuspender struct {
	mu    sync.Mutex
	calls map[string]int
	err   error
}

func (f *fakeSuspender) Suspend(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls["calls"]++
	return f.err
}

type policyFixture struct {
	db         *sql.DB
	repo       *Repository
	service    *Service
	suspender  *fakeSuspender
	userID     string
	credential string
	now        time.Time
}

func newPolicyFixture(t *testing.T) *policyFixture {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatalf("node: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-1','node-1','trojan','trojan',1,'0.0.0.0',8443,
		'{"network":"tcp","security":"tls"}',
		'{"enabled":true,"serverName":"edge.example.com","certificateFile":"/tmp/c","keyFile":"/tmp/k"}',0,0)`); err != nil {
		t.Fatalf("inbound: %v", err)
	}
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	userRepo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	userSvc, err := user.NewService(user.ServiceConfig{
		DB: db, Repo: userRepo, Coordinator: coordination.NewCoordinator(db),
		Gate: deployment.NewRepository(db),
	})
	if err != nil {
		t.Fatalf("user service: %v", err)
	}
	if _, err := userSvc.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "secret", IdempotencyKey: "policy-test",
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	var userID, credentialID string
	if err := db.QueryRow(`SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("user id: %v", err)
	}
	if err := db.QueryRow(`SELECT id FROM user_credentials LIMIT 1`).Scan(&credentialID); err != nil {
		t.Fatalf("credential id: %v", err)
	}
	now := time.UnixMilli(10_000_000)
	repo := NewRepository(db, func() time.Time { return now })
	suspender := &fakeSuspender{}
	service, err := NewService(ServiceConfig{
		Repo: repo, Cycles: traffic.NewCycleService(traffic.NewRepository(db)),
		Suspender: suspender, Audits: audit.NewRepository(db, secret.NewRedactor()),
	})
	if err != nil {
		t.Fatalf("policy service: %v", err)
	}
	return &policyFixture{db: db, repo: repo, service: service, suspender: suspender,
		userID: userID, credential: credentialID, now: now}
}

func (f *policyFixture) insertLedger(t *testing.T, delta int64, observedAt int64) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT OR IGNORE INTO core_epochs
		(id,node_id,pid,process_started_ms,reason,integrity_status,opened_at_ms)
		VALUES ('epoch-1','node-1',1,1,'DISCOVERED','OPEN',1)`); err != nil {
		t.Fatalf("epoch: %v", err)
	}
	if _, err := f.db.Exec(`INSERT INTO usage_ledger
		(id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,
		 counter_before,counter_after,observed_at_ms,idempotency_key,source)
		VALUES (?, 'node-1', ?, ?, 'epoch-1', 'UPLINK', ?, 0, ?, ?, ?, 'XRAY_STATS')`,
		ulid.Make().String(), f.userID, f.credential,
		delta, delta, observedAt, ulid.Make().String()); err != nil {
		t.Fatalf("ledger: %v", err)
	}
}

func (f *policyFixture) openCycle(t *testing.T) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO usage_cycles
		(id,user_id,starts_at_ms,baseline_bytes,reason,created_at_ms)
		VALUES ('cycle-1', ?, 1000, 0, 'CREATED', 1000)`, f.userID); err != nil {
		t.Fatalf("cycle: %v", err)
	}
}

func (f *policyFixture) setPolicy(t *testing.T, expiry, quota string, expires, limit *int64) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE users SET expiry_action=?, quota_action=?, expires_at_ms=?, traffic_limit_bytes=? WHERE id=?`,
		expiry, quota, expires, limit, f.userID); err != nil {
		t.Fatalf("set policy: %v", err)
	}
}

func (f *policyFixture) actionCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM policy_actions WHERE user_id=?`, f.userID).Scan(&count); err != nil {
		t.Fatalf("count actions: %v", err)
	}
	return count
}

func TestExpiryPolicySuspendsExactlyOnce(t *testing.T) {
	f := newPolicyFixture(t)
	expires := f.now.Add(-time.Minute).UnixMilli()
	f.setPolicy(t, "SUSPEND", "NONE", &expires, nil)

	var wg sync.WaitGroup
	for index := 0; index < 2; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report, err := f.service.RunOnce(context.Background())
			if err != nil {
				t.Errorf("RunOnce: %v", err)
				return
			}
			if report.Evaluated != 1 {
				t.Errorf("report = %+v", report)
			}
		}()
	}
	wg.Wait()
	if f.suspender.calls["calls"] != 1 {
		t.Fatalf("suspend calls = %d, want 1", f.suspender.calls["calls"])
	}
	if f.actionCount(t) != 1 {
		t.Fatalf("policy actions = %d", f.actionCount(t))
	}
	var state string
	if err := f.db.QueryRow(`SELECT state FROM policy_actions`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != StateSucceeded {
		t.Fatalf("state = %s", state)
	}
	// A later pass must not repeat the action.
	if _, err := f.service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.suspender.calls["calls"] != 1 {
		t.Fatalf("suspend calls after second pass = %d", f.suspender.calls["calls"])
	}
}

func TestQuotaPolicyUsesGlobalCycleAndSuspendsAtLimit(t *testing.T) {
	f := newPolicyFixture(t)
	f.openCycle(t)
	f.insertLedger(t, 60, 2000)
	f.insertLedger(t, 50, 3000)
	limit := int64(100)
	f.setPolicy(t, "NONE", "SUSPEND", nil, &limit)
	status, err := f.service.Evaluate(context.Background(), f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if status.UsedBytes != 110 || status.QuotaState != QuotaExceeded || status.Integrity != IntegrityComplete {
		t.Fatalf("status = %+v", status)
	}
	report, err := f.service.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Suspended != 1 || f.suspender.calls["calls"] != 1 {
		t.Fatalf("report = %+v calls=%d", report, f.suspender.calls["calls"])
	}
}

func TestQuotaGapIsIndeterminateAndNeverSuspends(t *testing.T) {
	f := newPolicyFixture(t)
	f.openCycle(t)
	f.insertLedger(t, 500, 2000)
	if _, err := f.db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,details_json,created_at_ms)
		VALUES ('gap-1','node-1','epoch-1','UNGRACEFUL_EXIT',2000,'{}',2000)`); err != nil {
		t.Fatal(err)
	}
	limit := int64(100)
	f.setPolicy(t, "NONE", "SUSPEND", nil, &limit)
	status, err := f.service.Evaluate(context.Background(), f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if status.QuotaState != QuotaIndeterminate || status.Integrity != IntegrityIncomplete || status.GapCount == 0 {
		t.Fatalf("status = %+v", status)
	}
	report, err := f.service.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.SkippedGap != 1 || f.suspender.calls["calls"] != 0 {
		t.Fatalf("report = %+v calls=%d", report, f.suspender.calls["calls"])
	}
	var state string
	if err := f.db.QueryRow(`SELECT state FROM policy_actions`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != StateSkippedGap {
		t.Fatalf("state = %s", state)
	}
	var audits int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action='policy.quota.indeterminate'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("indeterminate audits = %d", audits)
	}
	if _, err := f.service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action='policy.quota.indeterminate'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("repeated pass duplicated the audit: %d", audits)
	}
}

func TestGapOutsideCycleDoesNotBlockQuota(t *testing.T) {
	f := newPolicyFixture(t)
	f.openCycle(t)
	f.insertLedger(t, 500, 2000)
	if _, err := f.db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,ended_at_ms,details_json,created_at_ms)
		VALUES ('gap-old','node-1','epoch-1','UNGRACEFUL_EXIT',10,900,'{}',10)`); err != nil {
		t.Fatal(err)
	}
	limit := int64(100)
	f.setPolicy(t, "NONE", "SUSPEND", nil, &limit)
	status, err := f.service.Evaluate(context.Background(), f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if status.QuotaState != QuotaExceeded {
		t.Fatalf("status = %+v", status)
	}
}

func TestUpdatePolicyValidatesAndClears(t *testing.T) {
	f := newPolicyFixture(t)
	future := f.now.Add(time.Hour).UnixMilli()
	expiry, quota := ActionSuspend, ActionSuspend
	limit := int64(1000)
	status, err := f.repo.UpdatePolicy(context.Background(), f.userID, PolicyUpdate{
		ExpiryAction: &expiry, QuotaAction: &quota, ExpiresAtMs: &future, TrafficLimitBytes: &limit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.ExpiryAction != ActionSuspend || status.ExpiryState != ExpiryOK || status.QuotaState == QuotaNone {
		t.Fatalf("status = %+v", status)
	}
	none := ActionNone
	status, err = f.repo.UpdatePolicy(context.Background(), f.userID, PolicyUpdate{
		ExpiryAction: &none, QuotaAction: &none, ClearExpiry: true, ClearLimit: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status.ExpiresAtMs != nil || status.TrafficLimitBytes != nil || status.ExpiryState != ExpiryNone {
		t.Fatalf("cleared status = %+v", status)
	}
	bad := Action("DROP")
	if _, err := f.repo.UpdatePolicy(context.Background(), f.userID, PolicyUpdate{ExpiryAction: &bad}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("bad action error = %v", err)
	}
	past := f.now.Add(-time.Hour).UnixMilli()
	if _, err := f.repo.UpdatePolicy(context.Background(), f.userID, PolicyUpdate{ExpiresAtMs: &past}); err == nil {
		t.Fatal("past expiry was accepted")
	}
}
