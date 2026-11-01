package monitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"netdock/internal/database"
	"netdock/internal/secret"
)

func monitoringDB(t *testing.T) *sql.DB {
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
	if _, err := db.Exec(`INSERT INTO admins
		(id, username, password_hash, role, created_at_ms, updated_at_ms)
		VALUES ('admin-1', 'admin-1', 'x', 'OWNER', 0, 0)`); err != nil {
		t.Fatalf("admin: %v", err)
	}
	return db
}

func monitoringKeyring(t *testing.T) *secret.Keyring {
	t.Helper()
	cipher, err := secret.NewCipher(make([]byte, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	return keyring
}

func newEventService(t *testing.T, db *sql.DB, now time.Time) (*Service, *WebhookStore, *DeliveryQueue) {
	t.Helper()
	webhooks, err := NewWebhookStore(db, monitoringKeyring(t))
	if err != nil {
		t.Fatalf("webhook store: %v", err)
	}
	webhooks.now = func() time.Time { return now }
	queue := NewDeliveryQueue(db)
	service, err := NewService(ServiceConfig{DB: db, Webhooks: webhooks, Deliveries: queue,
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("event service: %v", err)
	}
	return service, webhooks, queue
}

func coreSignal(node string) Signal {
	return Signal{
		Fingerprint: "core:" + node + ":process", Kind: "CORE", Severity: SeverityCritical,
		Title: "Core process is not running", NodeID: node, ResourceType: "node", ResourceID: node,
		Details: map[string]any{"reason": "process_not_running"},
	}
}

func TestEventDedupAcknowledgeAndResolve(t *testing.T) {
	db := monitoringDB(t)
	now := time.UnixMilli(1_000_000)
	service, _, _ := newEventService(t, db, now)
	ctx := context.Background()
	if err := service.Reconcile(ctx, "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
		t.Fatal(err)
	}
	if err := service.Reconcile(ctx, "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
		t.Fatal(err)
	}
	events, total, err := service.List(ctx, EventFilter{State: StateOpen, Limit: 10})
	if err != nil || len(events) != 1 || total != 1 {
		t.Fatalf("events = %+v total=%d err=%v", events, total, err)
	}
	if events[0].OccurrenceCount != 2 || events[0].Severity != SeverityCritical {
		t.Fatalf("event = %+v", events[0])
	}
	acked, err := service.Acknowledge(ctx, events[0].ID, "admin-1")
	if err != nil || acked.State != StateAcknowledged {
		t.Fatalf("ack = %+v, %v", acked, err)
	}
	if err := service.Reconcile(ctx, "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
		t.Fatal(err)
	}
	events, _, _ = service.List(ctx, EventFilter{State: StateAcknowledged, Limit: 10})
	if len(events) != 1 {
		t.Fatalf("acknowledged events = %+v", events)
	}
	if err := service.Reconcile(ctx, "CORE", "node-1", nil); err != nil {
		t.Fatal(err)
	}
	events, _, _ = service.List(ctx, EventFilter{State: StateResolved, Limit: 10})
	if len(events) != 1 || events[0].ResolvedAtMs == nil {
		t.Fatalf("resolved events = %+v", events)
	}
	if _, err := service.Acknowledge(ctx, events[0].ID, "admin-1"); !errors.Is(err, ErrEventResolved) {
		t.Fatalf("ack resolved = %v", err)
	}
	// Recurrence after resolution creates a new event row.
	if err := service.Reconcile(ctx, "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("event rows = %d, want 2", rows)
	}
	summary, err := service.Summary(ctx)
	if err != nil || summary.Open != 1 || summary.Resolved != 1 || summary.Critical != 1 || summary.Unresolved != 1 {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
}

func TestConcurrentReconcileKeepsOneOpenEvent(t *testing.T) {
	db := monitoringDB(t)
	now := time.UnixMilli(1_000_000)
	service, _, _ := newEventService(t, db, now)
	var wg sync.WaitGroup
	for index := 0; index < 4; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := service.Reconcile(context.Background(), "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
				t.Errorf("reconcile: %v", err)
			}
		}()
	}
	wg.Wait()
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events WHERE state != 'RESOLVED'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("open rows = %d, want 1", rows)
	}
}

func TestWebhookValidationRejectsSSRFTargets(t *testing.T) {
	for _, target := range []string{
		"http://hooks.example.com/x",
		"https://127.0.0.1/x",
		"https://localhost/x",
		"https://10.0.0.1/x",
		"https://192.168.1.1/x",
		"https://172.16.0.1/x",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]/x",
		"https://[fc00::1]/x",
		"https://100.64.0.1/x",
		"https://user:pass@hooks.example.com/x",
		"https://hooks.example.com/x?token=secret",
		"https://hooks.example.com/x#fragment",
		"https://hooks.internal/x",
		"https://intranet/x",
	} {
		if _, err := ValidateWebhookURL(target); err == nil {
			t.Fatalf("SSRF target %q was accepted", target)
		}
	}
	if normalized, err := ValidateWebhookURL("https://hooks.example.com/inbound"); err != nil || normalized != "https://hooks.example.com/inbound" {
		t.Fatalf("valid target = %q, %v", normalized, err)
	}
}

func TestSafeDialRejectsInternalAddresses(t *testing.T) {
	dialer := &net.Dialer{Timeout: time.Second}
	for _, address := range []string{"127.0.0.1:443", "10.1.2.3:443", "[::1]:443", "169.254.169.254:443"} {
		if _, err := safeDial(context.Background(), dialer, address); err == nil {
			t.Fatalf("safeDial accepted %s", address)
		}
	}
}

func TestWebhookSecretIsEncryptedAndNeverReturned(t *testing.T) {
	db := monitoringDB(t)
	_, webhooks, _ := newEventService(t, db, time.UnixMilli(1000))
	view, err := webhooks.Put(context.Background(), "https://hooks.example.com/x", "super-secret-signing-key")
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	if !view.Configured || !view.SecretSet || view.URL != "https://hooks.example.com/x" {
		t.Fatalf("view = %+v", view)
	}
	var ciphertext []byte
	var nonce []byte
	var version int
	if err := db.QueryRow(`SELECT secret_ciphertext, secret_nonce, key_version FROM monitor_webhooks`).Scan(
		&ciphertext, &nonce, &version); err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) == "super-secret-signing-key" || len(ciphertext) == 0 || version != 1 {
		t.Fatalf("secret was not encrypted: ciphertext=%q version=%d", ciphertext, version)
	}
	target, decrypted, err := webhooks.loadSecret(context.Background())
	if err != nil || target != "https://hooks.example.com/x" || string(decrypted) != "super-secret-signing-key" {
		t.Fatalf("load secret = %q %q %v", target, decrypted, err)
	}
	encoded, _ := json.Marshal(view)
	if string(encoded) == "" || strings.Contains(string(encoded), "super-secret") {
		t.Fatalf("view leaked the secret: %s", encoded)
	}
}

func TestSignWebhookIsDeterministic(t *testing.T) {
	first := SignWebhook([]byte("secret-key-material"), "1700000000", []byte(`{"a":1}`))
	second := SignWebhook([]byte("secret-key-material"), "1700000000", []byte(`{"a":1}`))
	if first != second || len(first) != 64 {
		t.Fatalf("signature = %q %q", first, second)
	}
	if first == SignWebhook([]byte("other-key-material"), "1700000000", []byte(`{"a":1}`)) {
		t.Fatal("different secrets produced the same signature")
	}
	if first == SignWebhook([]byte("secret-key-material"), "1700000001", []byte(`{"a":1}`)) {
		t.Fatal("different timestamps produced the same signature")
	}
}

type fakeSender struct {
	mu    sync.Mutex
	calls int
	fail  int
	body  []byte
	key   []byte
	url   string
}

func (f *fakeSender) Send(_ context.Context, target string, secret []byte, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.url, f.key, f.body = target, append([]byte(nil), secret...), append([]byte(nil), body...)
	if f.calls <= f.fail {
		return &DeliveryError{Code: "HTTP_500"}
	}
	return nil
}

func TestDeliveryWorkerRetriesAndSignsPayload(t *testing.T) {
	db := monitoringDB(t)
	now := time.UnixMilli(1_000_000)
	service, webhooks, _ := newEventService(t, db, now)
	if _, err := webhooks.Put(context.Background(), "https://hooks.example.com/x", "super-secret-signing-key"); err != nil {
		t.Fatal(err)
	}
	if err := service.Reconcile(context.Background(), "CORE", "node-1", []Signal{coreSignal("node-1")}); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := db.QueryRow(`SELECT id FROM monitor_events`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	events, _, err := service.List(context.Background(), EventFilter{Limit: 1})
	if err != nil || len(events) != 1 {
		t.Fatalf("list: %v %v", events, err)
	}
	sender := &fakeSender{fail: 1}
	worker, err := NewDeliveryWorker(db, webhooks, sender, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker.now = func() time.Time { return now }
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempts int
	if err := db.QueryRow(`SELECT state, attempts FROM monitor_deliveries`).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "PENDING" || attempts != 1 {
		t.Fatalf("after first attempt state=%s attempts=%d", state, attempts)
	}
	now = now.Add(11 * time.Second)
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT state, attempts FROM monitor_deliveries`).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "SUCCEEDED" || sender.calls != 2 || string(sender.key) != "super-secret-signing-key" {
		t.Fatalf("state=%s attempts=%d calls=%d", state, attempts, sender.calls)
	}
	var envelope struct {
		Version    int    `json:"version"`
		Transition string `json:"transition"`
		Event      struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
		} `json:"event"`
	}
	if err := json.Unmarshal(sender.body, &envelope); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if envelope.Version != 1 || envelope.Transition != "OPEN" || envelope.Event.ID != eventID {
		t.Fatalf("envelope = %+v", envelope)
	}
}

type fakeSource struct {
	mu       sync.Mutex
	snapshot Snapshot
	err      error
}

func (f *fakeSource) Snapshot(context.Context, string) (Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot, f.err
}

func TestCollectorSignalsAndResolvesWithoutHTTPLiveness(t *testing.T) {
	db := monitoringDB(t)
	now := time.UnixMilli(1_000_000)
	service, _, _ := newEventService(t, db, now)
	source := &fakeSource{snapshot: Snapshot{
		CoreObserved: true, CoreRunning: false,
		ReadinessReady: false, ReadinessReason: "core is down",
		Workers:     []WorkerHealth{{Name: "reconciler", Running: true, Healthy: false}},
		Deployments: []DeploymentHealth{{ID: "dep-1", State: "DEGRADED", StartedAtMs: now.Add(-24 * time.Hour).UnixMilli()}},
		Gaps:        []GapHealth{{ID: "gap-1", Reason: "UNGRACEFUL_EXIT", StartedAtMs: now.Add(-2 * time.Hour).UnixMilli()}},
	}}
	collector, err := NewCollector(service, source, "node-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	collector.Now = func() time.Time { return now }
	if err := collector.CollectOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events WHERE state='OPEN'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 4 {
		var kinds string
		rows, _ := db.Query(`SELECT kind || ':' || severity FROM monitor_events WHERE state='OPEN' ORDER BY kind`)
		for rows.Next() {
			var kind string
			_ = rows.Scan(&kind)
			kinds += kind + " "
		}
		rows.Close()
		t.Fatalf("open events = %d, kinds = %s", events, kinds)
	}
	source.snapshot = Snapshot{CoreObserved: true, CoreRunning: true, ReadinessReady: true}
	if err := collector.CollectOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events WHERE state!='RESOLVED'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("unresolved events after recovery = %d", events)
	}
}

func TestCollectorSnapshotFailureDoesNotResolveExistingEvents(t *testing.T) {
	db := monitoringDB(t)
	now := time.UnixMilli(1_000_000)
	service, _, _ := newEventService(t, db, now)
	source := &fakeSource{snapshot: Snapshot{CoreObserved: true, CoreRunning: false}}
	collector, err := NewCollector(service, source, "node-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	collector.Now = func() time.Time { return now }
	if err := collector.CollectOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	source.err = errors.New("snapshot unavailable")
	if err := collector.CollectOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var unresolved int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events WHERE state!='RESOLVED' AND kind='CORE'`).Scan(&unresolved); err != nil {
		t.Fatal(err)
	}
	if unresolved != 1 {
		t.Fatalf("core events after snapshot failure = %d, want 1 (no false recovery)", unresolved)
	}
	var monitorEvents int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_events WHERE kind='MONITOR' AND state='OPEN'`).Scan(&monitorEvents); err != nil {
		t.Fatal(err)
	}
	if monitorEvents != 1 {
		t.Fatalf("monitor source events = %d", monitorEvents)
	}
}
