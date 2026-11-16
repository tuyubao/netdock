package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/health"
)

type fakeController struct {
	mu   sync.Mutex
	pid  int
	runs int
}

func (f *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return core.ProcessStatus{Running: true, PID: f.pid}, nil
}

func (f *fakeController) Restart(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pid++
	f.runs++
	return nil
}

type fakeUsers struct {
	mu    sync.Mutex
	users map[string][]core.RuntimeUser
}

func (f *fakeUsers) ListRuntimeUsers(_ context.Context, tag string) ([]core.RuntimeUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]core.RuntimeUser(nil), f.users[tag]...), nil
}

func (f *fakeUsers) AddRuntimeUser(_ context.Context, tag string, user core.RuntimeUser) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for index := range f.users[tag] {
		if f.users[tag][index].RuntimeKey == user.RuntimeKey {
			f.users[tag][index] = user
			return nil
		}
	}
	f.users[tag] = append(f.users[tag], user)
	return nil
}

func (f *fakeUsers) RemoveRuntimeUser(_ context.Context, tag, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := f.users[tag][:0]
	for _, user := range f.users[tag] {
		if user.RuntimeKey != key {
			kept = append(kept, user)
		}
	}
	f.users[tag] = kept
	return nil
}

type fakeStats struct{}

func (fakeStats) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{}, nil
}

type fakeValidator struct {
	valid bool
}

func (f fakeValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	return core.ValidationReport{Valid: f.valid, Validator: "fake"}, nil
}

type fakeVersion struct{}

func (fakeVersion) CoreVersion(context.Context) (string, error) { return "26.10.21", nil }

type fakeHealth struct {
	healthy  bool
	failNext int
	reports  []health.HealthReport
}

func (f *fakeHealth) Check(context.Context, health.DeploymentContext) health.HealthReport {
	if len(f.reports) > 0 {
		report := f.reports[0]
		f.reports = f.reports[1:]
		return report
	}
	ok := f.healthy
	if f.failNext > 0 {
		f.failNext--
		ok = false
	}
	return health.HealthReport{Healthy: ok, Results: []health.CheckResult{{Name: "process", Passed: ok}}}
}

func TestExecutorRetriesAStartupConnectionRaceWithoutRestartingAgain(t *testing.T) {
	f := newExecutorFixture(t, true)
	f.executor.healthRetryInterval = time.Millisecond
	f.executor.healthRetryTimeout = 200 * time.Millisecond
	f.health.reports = []health.HealthReport{
		{Healthy: false, Results: []health.CheckResult{
			{Name: "process", Passed: true}, {Name: "version", Passed: true},
			{Name: "api", Passed: false, Detail: "dial tcp 127.0.0.1:10085: connect: connection refused"},
			{Name: "listeners", Passed: false, Detail: "the listener is not bound yet"},
			{Name: "canary", Passed: false, Detail: "dial tcp 127.0.0.1:8443: connect: connection refused"},
		}},
		{Healthy: true, Results: []health.CheckResult{{Name: "process", Passed: true}}},
	}

	result := f.executor.Execute(context.Background(), applyCommand(t, "cmd-startup-race", 1,
		executorTemplate(18443), executorInbounds(18443), ""))
	if result.State != agentproto.StateSucceeded {
		t.Fatalf("apply result = %+v", result)
	}
	if f.control.runs != 1 {
		t.Fatalf("restarts = %d, want one controlled restart", f.control.runs)
	}
}

type executorFixture struct {
	executor *LocalExecutor
	dir      string
	users    *fakeUsers
	control  *fakeController
	health   *fakeHealth
}

func newExecutorFixture(t *testing.T, healthy bool) *executorFixture {
	t.Helper()
	dir := t.TempDir()
	tlsDir := filepath.Join(dir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutorTLS(t, tlsDir)
	users := &fakeUsers{users: map[string][]core.RuntimeUser{}}
	controller := &fakeController{pid: 100}
	checker := &fakeHealth{healthy: healthy}
	executor, err := NewLocalExecutor(LocalExecutorConfig{
		StateDir: dir, TLSDir: tlsDir, Controller: controller, Users: users,
		Stats: fakeStats{}, Validator: fakeValidator{valid: true}, Version: fakeVersion{},
		HealthFactory: func(string) HealthChecker { return checker },
		Now:           func() time.Time { return time.UnixMilli(1_000_000) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return &executorFixture{executor: executor, dir: dir, users: users, control: controller, health: checker}
}

func writeExecutorTLS(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "edge.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"edge.example.com"},
	}
	der, _ := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func executorTemplate(port uint32) []byte {
	config := map[string]any{
		"log":    map[string]any{"loglevel": "warning"},
		"api":    map[string]any{"tag": "api", "services": []string{"HandlerService", "StatsService"}},
		"stats":  map[string]any{},
		"policy": map[string]any{"levels": map[string]any{"0": map[string]any{"statsUserUplink": true, "statsUserDownlink": true}}},
		"inbounds": []any{
			map[string]any{"tag": "api", "listen": "127.0.0.1", "port": 10085, "protocol": "dokodemo-door",
				"settings": map[string]any{"address": "127.0.0.1"}},
			map[string]any{"tag": "trojan-tls", "listen": "0.0.0.0", "port": port, "protocol": "trojan",
				"settings": map[string]any{"clients": []any{map[string]any{"password": "secret", "email": "nd:cred-1"}}},
				"streamSettings": map[string]any{"network": "tcp", "security": "tls",
					"tlsSettings": map[string]any{"serverName": "edge.example.com", "alpn": []string{"h2"},
						"certificates": []any{map[string]any{"certificateFile": "cert.pem", "keyFile": "key.pem"}}}}},
		},
	}
	encoded, _ := json.Marshal(config)
	return encoded
}

func executorInbounds(port uint32) []agentproto.InboundSpec {
	return []agentproto.InboundSpec{{InboundID: "ib-1", Tag: "trojan-tls", Protocol: "trojan",
		ListenAddress: "0.0.0.0", ListenPort: port, AdvertisedHost: "edge.example.com",
		AdvertisedPort: 443, ServerName: "edge.example.com", ALPN: []string{"h2"}, Enabled: true}}
}

func applyCommand(t *testing.T, id string, fencing int64, template []byte, inbounds []agentproto.InboundSpec,
	expected string) agentproto.Command {
	t.Helper()
	sha := agentproto.Digest(template)
	payload, _ := json.Marshal(agentproto.ApplyConfigPayload{
		Generation: 1, ConfigSHA256: sha, Config: template, ExpectedActiveSHA256: expected,
		Reason: "test", Inbounds: inbounds, NodeAdvertisedHost: "edge.example.com",
	})
	return agentproto.Command{ID: id, NodeID: "node-1", Type: agentproto.CommandApplyConfig,
		PayloadSchemaVersion: 1, Generation: 1, FencingToken: fencing,
		DeadlineMs: time.Now().Add(time.Hour).UnixMilli(), Payload: payload, PayloadSHA256: agentproto.Digest(payload)}
}

func TestExecutorAppliesPortableConfigAndReconcilesUsers(t *testing.T) {
	f := newExecutorFixture(t, true)
	template := executorTemplate(18443)
	inbounds := executorInbounds(18443)
	result := f.executor.Execute(context.Background(), applyCommand(t, "cmd-apply", 1, template, inbounds, ""))
	if result.State != agentproto.StateSucceeded {
		t.Fatalf("apply result = %+v", result)
	}
	var applied agentproto.ApplyConfigResult
	if err := json.Unmarshal(result.Result, &applied); err != nil {
		t.Fatal(err)
	}
	if !applied.Healthy || applied.ObservedActiveSHA256 == "" || len(applied.Checks) == 0 {
		t.Fatalf("applied = %+v", applied)
	}
	active, err := os.ReadFile(filepath.Join(f.dir, "config", "active.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(active), `"certificateFile": "cert.pem"`) {
		t.Fatal("the active config still contains the portable reference")
	}
	if !strings.Contains(string(active), filepath.Join(f.dir, "tls", "cert.pem")) {
		t.Fatal("the active config does not carry the resolved local path")
	}
	// A stale expected hash fails closed before touching the file.
	stale := f.executor.Execute(context.Background(), applyCommand(t, "cmd-stale", 2, template, inbounds, "wrong-hash"))
	if stale.State != agentproto.StateFailed || stale.ErrorCode != "ACTIVE_HASH_MISMATCH" {
		t.Fatalf("stale = %+v", stale)
	}

	// Reconcile desired users and remove a stale nd: user.
	f.users.users["trojan-tls"] = []core.RuntimeUser{
		{RuntimeKey: "nd:stale", Protocol: core.ProtocolTrojan},
	}
	payload, _ := json.Marshal(agentproto.ReconcileUsersPayload{
		Generation: 1, ConfigSHA256: agentproto.Digest(template), Config: template,
		Users: []agentproto.UserSpec{{InboundTag: "trojan-tls", RuntimeKey: "nd:cred-1",
			Protocol: "TROJAN", Secret: "secret", Present: true}},
		Inbounds: inbounds, NodeAdvertisedHost: "edge.example.com", Observe: true,
	})
	reconcile := agentproto.Command{ID: "cmd-reconcile", NodeID: "node-1",
		Type: agentproto.CommandReconcileUsers, PayloadSchemaVersion: 1, Generation: 1,
		FencingToken: 3, DeadlineMs: time.Now().Add(time.Hour).UnixMilli(),
		Payload: payload, PayloadSHA256: agentproto.Digest(payload)}
	result = f.executor.Execute(context.Background(), reconcile)
	if result.State != agentproto.StateSucceeded {
		t.Fatalf("reconcile result = %+v", result)
	}
	var reconciled agentproto.ReconcileUsersResult
	if err := json.Unmarshal(result.Result, &reconciled); err != nil {
		t.Fatal(err)
	}
	if !reconciled.Verified || len(reconciled.ObservedUsers) != 1 || reconciled.ObservedUsers[0].RuntimeKey != "nd:cred-1" {
		t.Fatalf("reconciled = %+v", reconciled)
	}
	users := f.users.users["trojan-tls"]
	if len(users) != 1 || users[0].RuntimeKey != "nd:cred-1" {
		t.Fatalf("runtime users = %+v", users)
	}

	observe := agentproto.Command{ID: "cmd-observe", NodeID: "node-1",
		Type: agentproto.CommandObserveStatus, PayloadSchemaVersion: 1,
		FencingToken: 4, DeadlineMs: time.Now().Add(time.Hour).UnixMilli(),
		Payload: agentproto.EmptyPayload, PayloadSHA256: agentproto.Digest(agentproto.EmptyPayload)}
	result = f.executor.Execute(context.Background(), observe)
	if result.State != agentproto.StateSucceeded {
		t.Fatalf("observe = %+v", result)
	}
	var observation agentproto.ObserveStatusResult
	if err := json.Unmarshal(result.Result, &observation); err != nil {
		t.Fatal(err)
	}
	if !observation.CoreObserved || !observation.CoreRunning || !observation.VersionVerified ||
		observation.ActiveConfigSHA256 != agentproto.Digest(template) || len(observation.ObservedUsers) != 1 {
		t.Fatalf("observation = %+v", observation)
	}
}

func TestExecutorRollsBackFailedHealth(t *testing.T) {
	f := newExecutorFixture(t, true)
	template := executorTemplate(18443)
	inbounds := executorInbounds(18443)
	first := f.executor.Execute(context.Background(), applyCommand(t, "cmd-1", 1, template, inbounds, ""))
	if first.State != agentproto.StateSucceeded {
		t.Fatalf("first apply = %+v", first)
	}
	before, _ := os.ReadFile(filepath.Join(f.dir, "config", "active.json"))
	f.health.failNext = 1
	newTemplate := executorTemplate(18444)
	newInbounds := executorInbounds(18444)
	result := f.executor.Execute(context.Background(), applyCommand(t, "cmd-2", 2, newTemplate, newInbounds, ""))
	if result.State != agentproto.StateFailed || result.ErrorCode != "HEALTH_CHECK_FAILED" {
		t.Fatalf("failed apply = %+v", result)
	}
	var applied agentproto.ApplyConfigResult
	if err := json.Unmarshal(result.Result, &applied); err != nil {
		t.Fatal(err)
	}
	if !applied.RolledBack {
		t.Fatalf("rollback result = %+v", applied)
	}
	after, _ := os.ReadFile(filepath.Join(f.dir, "config", "active.json"))
	if string(after) != string(before) {
		t.Fatal("the previous active config was not restored")
	}
}

func TestExecutorEffectiveConfigFailureDoesNotRollbackAndReportsPhases(t *testing.T) {
	f := newExecutorFixture(t, true)
	firstTemplate := executorTemplate(18443)
	firstInbounds := executorInbounds(18443)
	if first := f.executor.Execute(context.Background(), applyCommand(t, "cmd-first", 1, firstTemplate, firstInbounds, "")); first.State != agentproto.StateSucceeded {
		t.Fatalf("first apply = %+v", first)
	}

	command := applyCommand(t, "cmd-effective", 2, executorTemplate(18444), executorInbounds(18444), agentproto.Digest(firstTemplate))
	var payload agentproto.ApplyConfigPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	payload.OperationID = "apply-remote-1"
	payload.ProposedPlan = "HOT"
	payload.NoRollback = true
	command.Payload, _ = json.Marshal(payload)
	command.PayloadSHA256 = agentproto.Digest(command.Payload)
	f.health.failNext = 1
	result := f.executor.Execute(context.Background(), command)
	if result.State != agentproto.StateFailed || result.ErrorCode != "HEALTH_CHECK_FAILED" {
		t.Fatalf("result = %+v", result)
	}
	var applied agentproto.ApplyConfigResult
	if err := json.Unmarshal(result.Result, &applied); err != nil {
		t.Fatal(err)
	}
	if applied.OperationID != "apply-remote-1" || applied.AppliedPlan != "RESTART" || applied.RolledBack || !applied.Degraded {
		t.Fatalf("applied = %+v", applied)
	}
	wantPhases := []string{"VALIDATING", "PLANNING", "WRITING_CONFIG", "RESTARTING", "HEALTH_CHECKING", "FAILED"}
	if strings.Join(applied.Phases, ",") != strings.Join(wantPhases, ",") {
		t.Fatalf("phases = %v", applied.Phases)
	}
	after, err := os.ReadFile(filepath.Join(f.dir, "config", "active.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, []byte(`"port": 18444`)) && !bytes.Contains(after, []byte(`"port":18444`)) {
		t.Fatal("failed candidate was rolled back")
	}
}

func TestExecutorRejectsAbsoluteTLSReferences(t *testing.T) {
	f := newExecutorFixture(t, true)
	template := strings.Replace(string(executorTemplate(18443)), `"certificateFile":"cert.pem"`,
		`"certificateFile":"/etc/shadow"`, 1)
	inbounds := executorInbounds(18443)
	result := f.executor.Execute(context.Background(), applyCommand(t, "cmd-abs", 1, []byte(template), inbounds, ""))
	if result.State != agentproto.StateFailed || result.ErrorCode != "INVALID_CONFIG_REFERENCE" {
		t.Fatalf("absolute reference = %+v", result)
	}
}

var _ = errors.New
