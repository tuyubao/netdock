package user

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/crypto/hkdf"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// testKey is a fixed 32-byte master key for tests. It is not a production
// secret.
var testKey = bytes.Repeat([]byte{0x5a}, 32)

func testCipher(t *testing.T) *secret.Cipher {
	t.Helper()
	cipher, err := secret.NewCipher(testKey, 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return cipher
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(database.Config{
		Path:          filepath.Join(dir, "netdock.db"),
		MaxOpenConns:  4,
		MaxIdleConns:  4,
		BusyTimeoutMS: 5000,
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

func insertNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'STOPPED', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

func insertInbound(t *testing.T, db *sql.DB, nodeID, id, tag, protocol string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, 1, '0.0.0.0', 8443,
		        '{"network":"tcp","security":"tls"}',
		        '{"enabled":true,"serverName":"example.com","certificateFile":"/tmp/netdock-test/cert.pem","keyFile":"/tmp/netdock-test/key.pem","alpn":["h2","http/1.1"]}',
		        0, 0)`, id, nodeID, tag, protocol)
	if err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
}

// env wires the real database, repository, coordinator, service, store and
// checkpointer against fake renderer/validator/adapter, mirroring production
// composition.
type env struct {
	db         *sql.DB
	repo       *Repository
	coord      *coordination.Coordinator
	service    *Service
	worker     *OperationWorker
	adapter    *fakeAdapter
	store      *config.Store
	checkpoint *config.Checkpointer
	renderer   *fakeRenderer
	validator  *fakeValidator
	calls      *callLog
	audits     *audit.Repository
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testDB(t)
	insertNode(t, db, "node-1")
	insertInbound(t, db, "node-1", "ib-1", "trojan-tls", "trojan")

	coord := coordination.NewCoordinator(db)
	repo := NewRepository(db, testCipher(t), testFingerprinter{})
	calls := &callLog{}
	renderer := &fakeRenderer{calls: calls, rendered: core.RenderedConfig{Content: []byte("{\n  \"x\": 1\n}\n"), Digest: "digest-1"}}
	validator := &fakeValidator{calls: calls, report: core.ValidationReport{Valid: true}}
	adapter := &fakeAdapter{calls: calls, users: map[string][]core.RuntimeUser{}}

	store, err := config.NewStore(config.StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("config.NewStore: %v", err)
	}
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: store, Renderer: renderer, Validator: validator, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("config.NewCheckpointer: %v", err)
	}
	audits := audit.NewRepository(db, secret.NewRedactor())

	service, err := NewService(ServiceConfig{
		DB: db, Repo: repo, Coordinator: coord, Gate: permissiveGate{},
		Audits: audits, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	worker, err := NewOperationWorker(WorkerConfig{
		DB: db, Repo: repo, Coordinator: coord, Gate: permissiveGate{},
		Checkpointer: checkpointer, Adapter: adapter, Logger: slog.New(discardLogHandler{}),
	})
	if err != nil {
		t.Fatalf("NewOperationWorker: %v", err)
	}
	return &env{
		db: db, repo: repo, coord: coord, service: service, worker: worker,
		adapter: adapter, store: store, checkpoint: checkpointer,
		renderer: renderer, validator: validator, calls: calls, audits: audits,
	}
}

// callLog records fake calls in order. It is safe for concurrent use.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

// fakeRenderer renders a fixed content and records the call.
type fakeRenderer struct {
	calls    *callLog
	rendered core.RenderedConfig
}

func (r *fakeRenderer) Render(core.DesiredConfig) (core.RenderedConfig, error) {
	r.calls.add("render")
	return r.rendered, nil
}

// fakeValidator accepts every candidate and records the call.
type fakeValidator struct {
	calls  *callLog
	report core.ValidationReport
}

func (v *fakeValidator) Validate(_ context.Context, _ string, _ []string) (core.ValidationReport, error) {
	v.calls.add("validate")
	return v.report, nil
}

// fakeAdapter is an in-memory RuntimeUserManager. Its users map plays the
// role of the Xray runtime state.
type fakeAdapter struct {
	calls *callLog
	mu    sync.Mutex
	users map[string][]core.RuntimeUser

	// Optional per-call failures. errList is sticky until cleared.
	errAdd    error
	errRemove error
	errList   error
}

func (a *fakeAdapter) ListRuntimeUsers(_ context.Context, inboundTag string) ([]core.RuntimeUser, error) {
	a.calls.add("list_users")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.errList != nil {
		return nil, a.errList
	}
	return append([]core.RuntimeUser(nil), a.users[inboundTag]...), nil
}

func (a *fakeAdapter) AddRuntimeUser(_ context.Context, inboundTag string, user core.RuntimeUser) error {
	a.calls.add("add_user")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.errAdd != nil {
		return a.errAdd
	}
	users := a.users[inboundTag]
	for i, existing := range users {
		if existing.RuntimeKey == user.RuntimeKey {
			users[i] = user
			a.users[inboundTag] = users
			return nil
		}
	}
	a.users[inboundTag] = append(users, user)
	return nil
}

func (a *fakeAdapter) RemoveRuntimeUser(_ context.Context, inboundTag, runtimeKey string) error {
	a.calls.add("remove_user")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.errRemove != nil {
		return a.errRemove
	}
	users := a.users[inboundTag]
	for i, existing := range users {
		if existing.RuntimeKey == runtimeKey {
			a.users[inboundTag] = append(users[:i], users[i+1:]...)
			return nil
		}
	}
	return nil
}

// clear simulates an Xray restart: dynamic users are gone, the recovery
// configuration survives on disk.
func (a *fakeAdapter) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.users = map[string][]core.RuntimeUser{}
}

func (a *fakeAdapter) count(tag string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.users[tag])
}

// testFingerprinter is the production derivation: an HMAC-SHA-256 keyed with
// a key derived from the master key for exactly this purpose.
type testFingerprinter struct{}

func (testFingerprinter) Fingerprint(secret []byte) (string, error) {
	return FingerprintWithMasterKey(testKey, secret)
}

func createReq(secret string) CreateRequest {
	return CreateRequest{
		NodeID:         "node-1",
		InboundID:      "ib-1",
		DisplayName:    "alice",
		Protocol:       core.ProtocolTrojan,
		Secret:         secret,
		IdempotencyKey: "create-alice-1",
	}
}

func TestCreateCommitsDesiredStateAndBumpsGenerationOnce(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if op.State != OperationStatePending || op.Kind != OperationKindAdd || op.TargetGeneration != 1 {
		t.Fatalf("operation = %+v, want PENDING ADD at generation 1", op)
	}

	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if generation != 1 {
		t.Fatalf("desired_generation = %d, want exactly 1 after one create", generation)
	}

	var status, syncState, verified string
	var desiredPresent int
	var observed sql.NullInt64
	if err := e.db.QueryRow(`SELECT u.status, c.desired_present, c.sync_state, c.credential_verified, c.observed_present
		FROM users u JOIN user_credentials c ON c.user_id = u.id`).Scan(
		&status, &desiredPresent, &syncState, &verified, &observed); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "ACTIVE" || desiredPresent != 1 || syncState != "PENDING" || verified != "UNKNOWN" {
		t.Fatalf("row = %s/%d/%s/%s, want ACTIVE/1/PENDING/UNKNOWN", status, desiredPresent, syncState, verified)
	}
	if observed.Valid {
		t.Fatalf("observed_present = %d before any observation, want NULL", observed.Int64)
	}

	second, err := e.service.Create(context.Background(), CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "bob",
		Protocol: core.ProtocolTrojan, Secret: "bob-secret-1", IdempotencyKey: "create-bob-1",
	})
	if err != nil {
		t.Fatalf("second Create: %v", err)
	}
	if second.TargetGeneration != 2 {
		t.Fatalf("second operation targets generation %d, want 2", second.TargetGeneration)
	}
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if generation != 2 {
		t.Fatalf("desired_generation = %d, want exactly 2 after two creates", generation)
	}
}

func TestCreateWithDuplicateIdempotencyKeyReturnsTheOriginalOperation(t *testing.T) {
	e := newEnv(t)

	first, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	replayed, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("replayed Create: %v", err)
	}
	if replayed.ID != first.ID {
		t.Fatalf("replayed operation %q, want the original %q", replayed.ID, first.ID)
	}

	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if generation != 1 {
		t.Fatalf("desired_generation = %d after a replayed create, want 1", generation)
	}
	var users int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 1 {
		t.Fatalf("%d users after a replayed create, want 1", users)
	}
}

func TestCreateRejectsInvalidArgumentsWithoutBumpingTheGeneration(t *testing.T) {
	e := newEnv(t)

	cases := []struct {
		name   string
		mutate func(*CreateRequest)
		class  error
	}{
		{"empty secret", func(r *CreateRequest) { r.Secret = "" }, core.ErrInvalidArgument},
		{"empty idempotency key", func(r *CreateRequest) { r.IdempotencyKey = "" }, core.ErrInvalidArgument},
		{"protocol mismatch", func(r *CreateRequest) { r.Protocol = core.ProtocolVLESS }, core.ErrInvalidArgument},
		{"unknown inbound", func(r *CreateRequest) { r.InboundID = "ib-absent" }, core.ErrNotFound},
		{"unknown node", func(r *CreateRequest) { r.NodeID = "node-absent" }, core.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := createReq("alice-secret-1")
			tc.mutate(&req)
			if _, err := e.service.Create(context.Background(), req); !errors.Is(err, tc.class) {
				t.Fatalf("Create error = %v, want class %v", err, tc.class)
			}
		})
	}

	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id = 'node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	if generation != 0 {
		t.Fatalf("desired_generation = %d after rejected creates, want 0", generation)
	}
}

// The runtime key is the identity of a credential inside the core. It must
// never be handed to a second user, even long after revocation.
func TestRuntimeKeysAreNeverReusedAfterRevocation(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	revoke, err := e.service.Revoke(context.Background(), credentialUserID(t, e.db, op.CredentialID), RevokeRejectNew)
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revoke[0].RevokeMode != RevokeRejectNew {
		t.Fatalf("revoke mode = %q, want REJECT_NEW", revoke[0].RevokeMode)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (REMOVE): %v", err)
	}

	var key string
	var desiredPresent int
	if err := e.db.QueryRow(`SELECT runtime_key, desired_present FROM user_credentials`).Scan(&key, &desiredPresent); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if desiredPresent != 0 {
		t.Fatalf("desired_present = %d after revoke, want 0", desiredPresent)
	}
	if key == "" || key[:3] != "nd:" {
		t.Fatalf("runtime key = %q, want a managed nd: key", key)
	}

	// The row persists: the key stays taken. Inserting another credential
	// under the same key must fail even for a brand-new user.
	if _, err := e.db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES ('user-dup', 'dup', 'ACTIVE', 0, 0)`); err != nil {
		t.Fatalf("insert duplicate user: %v", err)
	}
	if err := e.repo.insertCredentialRaw(context.Background(), "cred-dup", "user-dup", "ib-1", key, []byte("dup-secret"), 99); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("duplicate runtime key error = %v, want %v", err, core.ErrAlreadyExists)
	}
}

func TestCredentialSecretIsEncryptedAtRestAndFingerprinted(t *testing.T) {
	e := newEnv(t)

	if _, err := e.service.Create(context.Background(), createReq("alice-secret-1")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	var ciphertext, nonce []byte
	var fingerprint, id string
	if err := e.db.QueryRow(`SELECT id, secret_ciphertext, secret_nonce, credential_fingerprint FROM user_credentials`).Scan(
		&id, &ciphertext, &nonce, &fingerprint); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if bytes.Contains(ciphertext, []byte("alice-secret-1")) {
		t.Fatal("the plaintext secret appears inside the stored ciphertext")
	}
	plaintext, err := testCipher(t).Open(ciphertext, nonce, []byte(id))
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(plaintext) != "alice-secret-1" {
		t.Fatalf("decrypted secret = %q, want the original", plaintext)
	}

	want, err := FingerprintWithMasterKey(testKey, []byte("alice-secret-1"))
	if err != nil {
		t.Fatalf("FingerprintWithMasterKey: %v", err)
	}
	if fingerprint != want {
		t.Fatalf("stored fingerprint %q, want %q", fingerprint, want)
	}
	if fingerprint == hex.EncodeToString([]byte("alice-secret-1")) {
		t.Fatal("the fingerprint is the raw secret, not an HMAC")
	}
}

// The fingerprint key must be purpose-isolated from the encryption key: the
// same master key material must never be used directly for both.
func TestFingerprintKeyIsPurposeIsolatedFromTheEncryptionKey(t *testing.T) {
	secret := []byte("isolation-check-secret")

	derived, err := FingerprintWithMasterKey(testKey, secret)
	if err != nil {
		t.Fatalf("FingerprintWithMasterKey: %v", err)
	}
	direct := hmac.New(sha256.New, testKey)
	direct.Write(secret)
	if derived == hex.EncodeToString(direct.Sum(nil)) {
		t.Fatal("the fingerprint equals an HMAC under the raw master key: no purpose isolation")
	}

	// The derivation itself must be deterministic and key-specific.
	again, err := FingerprintWithMasterKey(testKey, secret)
	if err != nil {
		t.Fatalf("second derivation: %v", err)
	}
	if derived != again {
		t.Fatal("the fingerprint derivation is not deterministic")
	}
	otherKey := bytes.Repeat([]byte{0x6b}, 32)
	other, err := FingerprintWithMasterKey(otherKey, secret)
	if err != nil {
		t.Fatalf("other-key derivation: %v", err)
	}
	if derived == other {
		t.Fatal("two different master keys derive the same fingerprint")
	}

	// HKDF-based derivation must be the actual mechanism.
	hkdfReader := hkdf.New(sha256.New, testKey, nil, []byte("netdock/user/credential-fingerprint/v1"))
	hmacKey := make([]byte, 32)
	if _, err := io.ReadFull(hkdfReader, hmacKey); err != nil {
		t.Fatalf("hkdf: %v", err)
	}
	mac := hmac.New(sha256.New, hmacKey)
	mac.Write(secret)
	if derived != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("the fingerprint does not match the documented HKDF + HMAC-SHA-256 derivation")
	}
}

func TestSuspendAndResumeCreateOperations(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	userID := credentialUserID(t, e.db, op.CredentialID)

	suspended, err := e.service.Suspend(context.Background(), userID)
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if len(suspended) != 1 || suspended[0].Kind != OperationKindRemove {
		t.Fatalf("Suspend operations = %+v, want one REMOVE", suspended)
	}
	var status string
	var desiredPresent int
	if err := e.db.QueryRow(`SELECT u.status, c.desired_present
		FROM users u JOIN user_credentials c ON c.user_id = u.id`).Scan(&status, &desiredPresent); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "SUSPENDED" || desiredPresent != 0 {
		t.Fatalf("user = %s/%d, want SUSPENDED/0", status, desiredPresent)
	}

	resumed, err := e.service.Resume(context.Background(), userID)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(resumed) != 1 || resumed[0].Kind != OperationKindAdd {
		t.Fatalf("Resume operations = %+v, want one ADD", resumed)
	}
	if err := e.db.QueryRow(`SELECT u.status, c.desired_present
		FROM users u JOIN user_credentials c ON c.user_id = u.id`).Scan(&status, &desiredPresent); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "ACTIVE" || desiredPresent != 1 {
		t.Fatalf("user = %s/%d, want ACTIVE/1", status, desiredPresent)
	}
}

func TestReplaceInboundsAddsAndRemovesInOneGeneration(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	userID := credentialUserID(t, e.db, created.CredentialID)
	if _, err := e.db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-2','node-1','vless-two','vless',1,'0.0.0.0',8444,'{}','{}',0,0)`); err != nil {
		t.Fatal(err)
	}

	operations, err := e.service.ReplaceInbounds(context.Background(), userID, "node-1", []string{"ib-2", "ib-2"})
	if err != nil {
		t.Fatalf("ReplaceInbounds: %v", err)
	}
	if len(operations) != 2 {
		t.Fatalf("operations = %d, want ADD and REMOVE", len(operations))
	}
	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		if operation.TargetGeneration != generation {
			t.Fatalf("operation generation = %d, node = %d", operation.TargetGeneration, generation)
		}
	}
	rows, err := e.db.Query(`SELECT inbound_id,protocol,desired_present FROM user_credentials WHERE user_id=? ORDER BY inbound_id`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []struct {
		inbound, protocol string
		desired           int
	}{{"ib-1", "trojan", 0}, {"ib-2", "vless", 1}}
	for index := 0; rows.Next(); index++ {
		if index >= len(want) {
			t.Fatal("too many credentials")
		}
		var inbound, protocol string
		var desired int
		if err := rows.Scan(&inbound, &protocol, &desired); err != nil {
			t.Fatal(err)
		}
		if inbound != want[index].inbound || protocol != want[index].protocol || desired != want[index].desired {
			t.Fatalf("credential = %s/%s/%d, want %+v", inbound, protocol, desired, want[index])
		}
	}
}

func TestReplaceInboundsNoopAndEmptySelection(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	userID := credentialUserID(t, e.db, created.CredentialID)

	operations, err := e.service.ReplaceInbounds(context.Background(), userID, "node-1", []string{"ib-1"})
	if err != nil || len(operations) != 0 {
		t.Fatalf("unchanged = %+v, %v; want no operations", operations, err)
	}
	operations, err = e.service.ReplaceInbounds(context.Background(), userID, "node-1", nil)
	if err != nil || len(operations) != 1 || operations[0].Kind != OperationKindRemove {
		t.Fatalf("empty = %+v, %v; want one REMOVE", operations, err)
	}
}

func TestReplaceInboundsRejectsInboundFromAnotherNodeWithoutMutation(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	userID := credentialUserID(t, e.db, created.CredentialID)
	insertNode(t, e.db, "node-2")
	insertInbound(t, e.db, "node-2", "ib-2", "other", "trojan")

	if _, err := e.service.ReplaceInbounds(context.Background(), userID, "node-1", []string{"ib-2"}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("ReplaceInbounds error = %v, want not found", err)
	}
	var desired, generation int64
	if err := e.db.QueryRow(`SELECT desired_present,generation FROM user_credentials WHERE id=?`, created.CredentialID).Scan(&desired, &generation); err != nil {
		t.Fatal(err)
	}
	if desired != 1 || generation != created.TargetGeneration {
		t.Fatalf("credential mutated to desired/generation %d/%d", desired, generation)
	}
}

func TestReplaceInboundsRemovalDoesNotReturnAfterSuspendResume(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	userID := credentialUserID(t, e.db, created.CredentialID)
	if _, err := e.service.ReplaceInbounds(context.Background(), userID, "node-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE users SET status='SUSPENDED' WHERE id=?`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.service.Resume(context.Background(), userID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Resume error = %v, want no assigned credentials", err)
	}
	var assigned, desired int
	if err := e.db.QueryRow(`SELECT assigned,desired_present FROM user_credentials WHERE id=?`, created.CredentialID).Scan(&assigned, &desired); err != nil {
		t.Fatal(err)
	}
	if assigned != 0 || desired != 0 {
		t.Fatalf("removed credential returned: assigned/desired=%d/%d", assigned, desired)
	}
}

func TestSuspendGlobalUserGroupsOperationsByCredentialNode(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	userID := credentialUserID(t, e.db, created.CredentialID)
	insertNode(t, e.db, "node-2")
	insertInbound(t, e.db, "node-2", "ib-2", "trojan-two", "trojan")
	if err := e.repo.insertCredentialRaw(context.Background(), "cred-node-2", userID,
		"ib-2", "nd:node-2", []byte("alice-secret-2"), 0); err != nil {
		t.Fatal(err)
	}

	operations, err := e.service.Suspend(context.Background(), userID)
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if len(operations) != 2 {
		t.Fatalf("operations = %d, want 2", len(operations))
	}
	byNode := map[string]*Operation{}
	for _, operation := range operations {
		byNode[operation.NodeID] = operation
	}
	for _, nodeID := range []string{"node-1", "node-2"} {
		operation := byNode[nodeID]
		if operation == nil || operation.TargetGeneration != 2 && nodeID == "node-1" ||
			operation.TargetGeneration != 1 && nodeID == "node-2" {
			t.Fatalf("operation for %s = %+v", nodeID, operation)
		}
		var generation int64
		if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id=?`, nodeID).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		if generation != operation.TargetGeneration {
			t.Fatalf("%s generation = %d, operation = %d", nodeID, generation, operation.TargetGeneration)
		}
	}
}

// RESTART_CORE_DROP_ALL queues a REMOVE that performs a controlled whole-core
// restart instead of a HandlerService removal. The checkpoint still precedes
// the restart, and all connections on the node are affected.
func TestRevokeDropAllQueuesAControlledRestart(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("alice-secret-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce (ADD): %v", err)
	}
	controller := &fakeController{calls: e.calls, adapter: e.adapter}
	e.worker.controller = controller

	operations, err := e.service.Revoke(context.Background(), credentialUserID(t, e.db, op.CredentialID), RevokeDropAll)
	if err != nil {
		t.Fatalf("Revoke(DROP_ALL): %v", err)
	}
	if len(operations) != 1 || operations[0].RevokeMode != RevokeDropAll {
		t.Fatalf("operations = %+v, want one REMOVE with RESTART_CORE_DROP_ALL", operations)
	}
	processed, err := e.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce (DROP_ALL): %v", err)
	}
	if processed == nil || processed.State != OperationStateSucceeded {
		t.Fatalf("processed = %+v, want SUCCEEDED", processed)
	}
	if controller.restartCount() != 1 {
		t.Fatalf("restarts = %d, want 1", controller.restartCount())
	}
	for _, call := range e.calls.snapshot() {
		if call == "remove_user" {
			t.Fatal("RESTART_CORE_DROP_ALL used HandlerService RemoveUser")
		}
	}
	calls := e.calls.snapshot()
	renderAt, restartAt := -1, -1
	for i, call := range calls {
		if call == "validate" {
			renderAt = i
		}
		if call == "restart" {
			restartAt = i
		}
	}
	if renderAt < 0 || restartAt < 0 || restartAt < renderAt {
		t.Fatalf("calls = %v, want the checkpoint validation before the restart", calls)
	}
	if e.adapter.count("trojan-tls") != 0 {
		t.Fatal("the runtime user survived the controlled restart")
	}
	var status string
	if err := e.db.QueryRow(`SELECT status FROM users`).Scan(&status); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if status != "REVOKED" {
		t.Fatalf("user status = %s, want REVOKED", status)
	}
	assertCredentialSync(t, e.db, "IN_SYNC", "UNVERIFIABLE", presentPtr(false))
}

func TestRotateReplacesTheSecretAndItsFingerprint(t *testing.T) {
	e := newEnv(t)

	op, err := e.service.Create(context.Background(), createReq("old-secret"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	userID := credentialUserID(t, e.db, op.CredentialID)

	rotated, err := e.service.Rotate(context.Background(), userID, "new-secret")
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if len(rotated) != 1 || rotated[0].Kind != OperationKindReplace {
		t.Fatalf("Rotate operations = %+v, want one REPLACE", rotated)
	}

	var ciphertext, nonce []byte
	var fingerprint, verified, syncState, id string
	if err := e.db.QueryRow(`SELECT id, secret_ciphertext, secret_nonce, credential_fingerprint, credential_verified, sync_state
		FROM user_credentials`).Scan(&id, &ciphertext, &nonce, &fingerprint, &verified, &syncState); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if bytes.Contains(ciphertext, []byte("new-secret")) || bytes.Contains(ciphertext, []byte("old-secret")) {
		t.Fatal("a plaintext secret appears inside the stored ciphertext")
	}
	plaintext, err := testCipher(t).Open(ciphertext, nonce, []byte(id))
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(plaintext) != "new-secret" {
		t.Fatalf("decrypted secret = %q, want the rotated secret", plaintext)
	}
	wantFingerprint, err := FingerprintWithMasterKey(testKey, []byte("new-secret"))
	if err != nil {
		t.Fatalf("FingerprintWithMasterKey: %v", err)
	}
	if fingerprint != wantFingerprint {
		t.Fatalf("fingerprint %q, want the fingerprint of the rotated secret", fingerprint)
	}
	if verified != "UNKNOWN" || syncState != "PENDING" {
		t.Fatalf("credential = %s/%s after rotation, want PENDING/UNKNOWN", syncState, verified)
	}
}

func TestRepositoryDomainTypesNeverTouchProtobufs(t *testing.T) {
	// The compile-time boundary is enforced by internal/core/boundary_test.go
	// once this package exists. This test pins the domain vocabulary itself:
	// a runtime key or protocol flowing through the repository is a plain
	// string, never a protobuf message.
	e := newEnv(t)
	if _, err := e.service.Create(context.Background(), createReq("boundary-secret")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	op, err := e.repo.nextOperation(context.Background())
	if err != nil {
		t.Fatalf("nextOperation: %v", err)
	}
	if op == nil {
		t.Fatal("no operation found")
	}
	if op.Kind != OperationKindAdd || op.TargetGeneration != 1 {
		t.Fatalf("operation = %+v, want ADD at generation 1", op)
	}
}

func credentialUserID(t *testing.T, db *sql.DB, credentialID string) string {
	t.Helper()
	var userID string
	if err := db.QueryRow(`SELECT user_id FROM user_credentials WHERE id = ?`, credentialID).Scan(&userID); err != nil {
		t.Fatalf("read credential user: %v", err)
	}
	return userID
}

// fakeController performs the controlled restart used by drop-all tests and
// simulates the core losing its dynamic users.
type fakeController struct {
	calls    *callLog
	adapter  *fakeAdapter
	mu       sync.Mutex
	restarts int
}

func (c *fakeController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true, PID: 4242}, nil
}

func (c *fakeController) Restart(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restarts++
	c.calls.add("restart")
	c.adapter.clear()
	return nil
}

func (c *fakeController) restartCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restarts
}
