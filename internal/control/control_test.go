package control

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/database"
	"netdock/internal/secret"
)

func controlDB(t *testing.T) *sql.DB {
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
	return db
}

func controlKeyring(t *testing.T) *secret.Keyring {
	t.Helper()
	cipher, err := secret.NewCipher(make([]byte, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatal(err)
	}
	return keyring
}

type agentIdentity struct {
	key *ecdsa.PrivateKey
	csr []byte
}

func newAgentCSR(t *testing.T, nodeID string) agentIdentity {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := url.Parse(agentproto.NodeURI(nodeID))
	template := &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: nodeID}, URIs: []*url.URL{uri},
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		t.Fatal(err)
	}
	return agentIdentity{key: key, csr: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})}
}

type controlFixture struct {
	db     *sql.DB
	nodes  *NodeService
	ca     *CA
	enroll *EnrollmentService
	now    time.Time
	clock  *time.Time
	nodeID string
}

func (f *controlFixture) advance(delta time.Duration) {
	f.now = f.now.Add(delta)
	*f.clock = f.now
}

func newControlFixture(t *testing.T) *controlFixture {
	t.Helper()
	db := controlDB(t)
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	clock := &now
	keyring := controlKeyring(t)
	nodes, err := NewNodeService(db, func() time.Time { return *clock })
	if err != nil {
		t.Fatal(err)
	}
	node, err := nodes.Create(context.Background(), "edge-1", "edge.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := LoadOrCreateCA(context.Background(), db, keyring, func() time.Time { return *clock })
	if err != nil {
		t.Fatal(err)
	}
	enroll, err := NewEnrollmentService(db, ca, make([]byte, 32), func() time.Time { return *clock })
	if err != nil {
		t.Fatal(err)
	}
	return &controlFixture{db: db, nodes: nodes, ca: ca, enroll: enroll, now: now, clock: clock, nodeID: node.ID}
}

func TestCAKeyIsEncryptedAndSurvivesReload(t *testing.T) {
	f := newControlFixture(t)
	var ciphertext, nonce []byte
	var version int
	if err := f.db.QueryRow(`SELECT key_ciphertext, key_nonce, key_version FROM agent_ca`).Scan(
		&ciphertext, &nonce, &version); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) == 0 || len(nonce) == 0 || version != 1 {
		t.Fatalf("CA key storage is malformed")
	}
	if strings.Contains(string(ciphertext), "PRIVATE KEY") {
		t.Fatal("CA key appears to be stored in plaintext")
	}
	reloaded, err := LoadOrCreateCA(context.Background(), f.db, controlKeyring(t), func() time.Time { return f.now })
	if err != nil {
		t.Fatalf("reload CA: %v", err)
	}
	if string(reloaded.CertificatePEM()) != string(f.ca.CertificatePEM()) {
		t.Fatal("reloaded CA differs from the stored CA")
	}
}

func TestEnrollmentIsSingleUseBoundAndRenews(t *testing.T) {
	f := newControlFixture(t)
	token, plaintext, err := f.enroll.CreateToken(context.Background(), f.nodeID, "edge", time.Hour, "")
	if err != nil || token.ID == "" || len(plaintext) < 40 {
		t.Fatalf("token = %+v %q %v", token, plaintext, err)
	}
	var stored string
	if err := f.db.QueryRow(`SELECT token_hmac FROM agent_enrollment_tokens`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == plaintext || strings.Contains(stored, plaintext) {
		t.Fatal("the enrollment token plaintext is stored")
	}
	agent := newAgentCSR(t, f.nodeID)
	bundle, err := f.enroll.Enroll(context.Background(), f.nodeID, plaintext, agent.csr)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if bundle.NodeID != f.nodeID || bundle.Serial == "" || bundle.NotAfterMs <= f.now.UnixMilli() {
		t.Fatalf("bundle = %+v", bundle)
	}
	block, _ := pem.Decode([]byte(bundle.CertificatePEM))
	if block == nil {
		t.Fatal("issued certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: f.ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		CurrentTime: f.now,
	}); err != nil {
		t.Fatalf("certificate chain: %v", err)
	}
	nodeID, err := NodeIDFromCertificate(leaf)
	if err != nil || nodeID != f.nodeID {
		t.Fatalf("certificate node binding = %q, %v", nodeID, err)
	}
	if _, err := f.enroll.Enroll(context.Background(), f.nodeID, plaintext, agent.csr); !errors.Is(err, ErrEnrollmentNotFound) {
		t.Fatalf("token reuse = %v", err)
	}
	identity, err := f.enroll.Authenticate(context.Background(), SerialFromCertificate(leaf))
	if err != nil || identity.NodeID != f.nodeID {
		t.Fatalf("authenticate = %+v, %v", identity, err)
	}

	renewAgent := newAgentCSR(t, f.nodeID)
	renewed, err := f.enroll.Renew(context.Background(), f.nodeID, SerialFromCertificate(leaf), renewAgent.csr)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.Serial == bundle.Serial {
		t.Fatal("renewal returned the same serial")
	}
	// The old certificate remains valid during the overlap window.
	if _, err := f.enroll.Authenticate(context.Background(), SerialFromCertificate(leaf)); err != nil {
		t.Fatalf("old certificate during overlap: %v", err)
	}
	revoked, err := f.enroll.RevokeNode(context.Background(), f.nodeID, "owner revoked")
	if err != nil || revoked != 2 {
		t.Fatalf("revoke = %d, %v", revoked, err)
	}
	if _, err := f.enroll.Authenticate(context.Background(), renewed.Serial); !errors.Is(err, ErrAgentUnauthorized) {
		t.Fatalf("revoked certificate authenticate = %v", err)
	}
	var status string
	if err := f.db.QueryRow(`SELECT agent_status FROM nodes WHERE id = ?`, f.nodeID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "REVOKED" {
		t.Fatalf("node status = %s", status)
	}
}

func TestEnrollmentRejectsWrongBindingAndPreservesToken(t *testing.T) {
	f := newControlFixture(t)
	_, plaintext, err := f.enroll.CreateToken(context.Background(), f.nodeID, "", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.nodes.Create(context.Background(), "edge-2", "edge2.example.com")
	if err != nil {
		t.Fatal(err)
	}
	wrong := newAgentCSR(t, other.ID)
	if _, err := f.enroll.Enroll(context.Background(), f.nodeID, plaintext, wrong.csr); err == nil {
		t.Fatal("a CSR bound to another node was accepted")
	}
	correct := newAgentCSR(t, f.nodeID)
	if _, err := f.enroll.Enroll(context.Background(), f.nodeID, plaintext, correct.csr); err != nil {
		t.Fatalf("token was consumed by a rejected CSR: %v", err)
	}
}

func TestNodeCRUDAndHeartbeat(t *testing.T) {
	f := newControlFixture(t)
	if _, err := f.nodes.Create(context.Background(), "edge-1", ""); !errors.Is(err, ErrNodeExists) {
		t.Fatalf("duplicate name = %v", err)
	}
	host := "new.example.com"
	updated, err := f.nodes.Update(context.Background(), f.nodeID, NodeUpdate{AdvertisedHost: &host})
	if err != nil || updated.AdvertisedHost != host {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if _, err := f.nodes.Update(context.Background(), f.nodeID, NodeUpdate{AdvertisedHost: ptrString("127.0.0.1")}); err == nil {
		t.Fatal("loopback advertised host was accepted")
	}
	if _, err := f.db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-1',?,'trojan','trojan',1,'0.0.0.0',443,'{}','{}',0,0)`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	if err := f.nodes.Delete(context.Background(), f.nodeID); !errors.Is(err, ErrNodeInUse) {
		t.Fatalf("delete in-use node = %v", err)
	}
	if err := f.nodes.RecordHeartbeat(context.Background(), f.nodeID, "1.0.0", map[string]any{"x": 1}); !errors.Is(err, ErrAgentUnauthorized) {
		t.Fatalf("heartbeat for non-managed node = %v", err)
	}
	if _, err := f.db.Exec(`UPDATE nodes SET agent_managed=1 WHERE id=?`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	if err := f.nodes.RecordHeartbeat(context.Background(), f.nodeID, "1.0.0", map[string]any{"x": 1}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	node, err := f.nodes.Find(context.Background(), f.nodeID)
	if err != nil || node.AgentStatus != "ONLINE" || node.LastSeenAtMs == nil {
		t.Fatalf("heartbeat node = %+v, %v", node, err)
	}
	f.advance(10 * time.Minute)
	if changed, err := f.nodes.MarkOffline(context.Background(), 5*time.Minute); err != nil || changed != 1 {
		t.Fatalf("mark offline = %d, %v", changed, err)
	}
}

func TestHeartbeatPersistsHostTelemetry(t *testing.T) {
	f := newControlFixture(t)
	if _, err := f.db.Exec(`UPDATE nodes SET agent_managed=1 WHERE id=?`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	host := &agentproto.HostSnapshot{Available: true, ObservedAtMs: 1234, CPUUsagePercent: 12.5, MemoryUsedBytes: 10, MemoryTotalBytes: 20, StorageUsedBytes: 30, StorageTotalBytes: 40, NetworkUpBps: 50, NetworkDownBps: 60}
	if err := f.nodes.RecordHeartbeat(context.Background(), f.nodeID, "1.2.3", map[string]any{"traffic": true}, host); err != nil {
		t.Fatal(err)
	}
	got, err := f.nodes.Telemetry(context.Background(), f.nodeID)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := f.nodes.ListTelemetry(context.Background())
	if err != nil || hosts[f.nodeID] == nil || hosts[f.nodeID].NetworkDownBps != 60 {
		t.Fatalf("unexpected telemetry list: %#v err=%v", hosts, err)
	}
	if got == nil || got.CPUUsagePercent != 12.5 || got.NetworkDownBps != 60 {
		t.Fatalf("unexpected telemetry: %#v", got)
	}
}

func ptrString(value string) *string { return &value }
