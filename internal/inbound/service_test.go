package inbound_test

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
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/inbound"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path:         filepath.Join(t.TempDir(), "netdock.db"),
		MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	return db
}

// writeCertificate creates a throwaway self-signed certificate/key pair in
// dir and returns their file names.
func writeCertificate(t *testing.T, dir, name string) (string, string) {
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
	certName, keyName := name+".crt", name+".key"
	if err := os.WriteFile(filepath.Join(dir, certName), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, keyName), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certName, keyName
}

type env struct {
	db      *sql.DB
	service *inbound.Service
	tlsDir  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testDB(t)
	tlsDir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatalf("mkdir tls: %v", err)
	}
	resolver, err := inbound.NewTLSResolver(tlsDir)
	if err != nil {
		t.Fatalf("NewTLSResolver: %v", err)
	}
	service, err := inbound.NewService(inbound.ServiceConfig{
		DB: db, Repo: inbound.NewRepository(db), Coordinator: coordination.NewCoordinator(db),
		Gate: deployment.NewRepository(db), TLS: resolver,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return &env{db: db, service: service, tlsDir: tlsDir}
}

func (e *env) tlsRef(t *testing.T, name string) inbound.TLSRef {
	t.Helper()
	certName, keyName := writeCertificate(t, e.tlsDir, name)
	return inbound.TLSRef{ServerName: name, CertificateRef: certName, KeyRef: keyName, ALPN: []string{"h2", "http/1.1"}}
}

func (e *env) generation(t *testing.T) int64 {
	t.Helper()
	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	return generation
}

func TestCreateInboundBumpsGenerationOnceAndStoresControlledTLSRefs(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: e.tlsRef(t, "example.com"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.DesiredGeneration != 1 || e.generation(t) != 1 {
		t.Fatalf("generation = %d (db %d), want exactly one increment", created.DesiredGeneration, e.generation(t))
	}
	if created.Revision != 1 {
		t.Fatalf("revision = %d, want 1", created.Revision)
	}
	var tlsJSON string
	if err := e.db.QueryRow(`SELECT tls_json FROM inbounds WHERE id = ?`, created.ID).Scan(&tlsJSON); err != nil {
		t.Fatalf("read tls_json: %v", err)
	}
	if !contains(tlsJSON, `"certificateRef":"example.com.crt"`) || !contains(tlsJSON, `"certificateFile":`) {
		t.Fatalf("tls_json does not carry the resolved reference: %s", tlsJSON)
	}
	view, err := e.service.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.TLS.CertificateRef != "example.com.crt" || view.TLS.KeyRef != "example.com.key" {
		t.Fatalf("view TLS refs = %+v", view.TLS)
	}
	if contains(tlsJSON, filepath.Dir(e.tlsDir)+"/netdock.db") {
		t.Fatal("unexpected path content")
	}
}

func TestCreateInboundRejectsDuplicateTagAndPortWithoutBumpingGeneration(t *testing.T) {
	e := newEnv(t)
	tls := e.tlsRef(t, "example.com")
	first, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: tls,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolVLESS,
		ListenAddress: "0.0.0.0", Port: 9443, Enabled: true, TLS: tls,
	}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("duplicate tag error = %v, want ErrAlreadyExists", err)
	}
	if _, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "vless-tls", Protocol: core.ProtocolVLESS,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: tls,
	}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("duplicate port error = %v, want ErrAlreadyExists", err)
	}
	if e.generation(t) != 1 {
		t.Fatalf("generation = %d after rejected creates, want 1", e.generation(t))
	}
	if err := e.service.Delete(context.Background(), first.ID, 1); err != nil {
		t.Fatalf("cleanup delete: %v", err)
	}
}

func TestUpdateInboundRequiresExpectedRevisionAndBumpsGeneration(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: e.tlsRef(t, "example.com"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tag := "trojan-renamed"
	updated, err := e.service.Update(context.Background(), inbound.UpdateRequest{
		ID: created.ID, ExpectedRevision: 1, Tag: &tag,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Revision != 2 || updated.DesiredGeneration != 2 {
		t.Fatalf("updated revision/generation = %d/%d, want 2/2", updated.Revision, updated.DesiredGeneration)
	}
	if e.generation(t) != 2 {
		t.Fatalf("db generation = %d, want 2", e.generation(t))
	}
	if _, err := e.service.Update(context.Background(), inbound.UpdateRequest{
		ID: created.ID, ExpectedRevision: 1, Tag: &tag,
	}); !errors.Is(err, inbound.ErrRevisionConflict) {
		t.Fatalf("stale update error = %v, want ErrRevisionConflict", err)
	}
	if e.generation(t) != 2 {
		t.Fatalf("a stale update bumped the generation to %d", e.generation(t))
	}
	disabled := false
	updated, err = e.service.Update(context.Background(), inbound.UpdateRequest{
		ID: created.ID, ExpectedRevision: 2, Enabled: &disabled,
	})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if updated.Enabled {
		t.Fatal("the inbound is still enabled")
	}
}

func TestDeleteInboundProtectsReferences(t *testing.T) {
	e := newEnv(t)
	created, err := e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: e.tlsRef(t, "example.com"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES ('u-1','alice','ACTIVE',0,0)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO user_credentials
		(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext, secret_nonce,
		 key_version, desired_present, sync_state, generation, created_at_ms, updated_at_ms)
		VALUES ('c-1','u-1',?,'trojan','nd:c1',x'00',x'00',1,0,'IN_SYNC',1,0,0)`, created.ID); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	before := e.generation(t)
	if err := e.service.Delete(context.Background(), created.ID, created.Revision); !errors.Is(err, inbound.ErrInUse) {
		t.Fatalf("delete error = %v, want ErrInUse", err)
	}
	if e.generation(t) != before {
		t.Fatal("a refused delete bumped the generation")
	}
	if _, err := e.db.Exec(`DELETE FROM user_credentials WHERE id='c-1'`); err != nil {
		t.Fatalf("remove credential: %v", err)
	}
	if err := e.service.Delete(context.Background(), created.ID, created.Revision); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if e.generation(t) != before+1 {
		t.Fatalf("generation = %d after delete, want %d", e.generation(t), before+1)
	}
	if _, err := e.service.Get(context.Background(), created.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
}

func TestTLSResolverRejectsPathsAndUnsafeReferences(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	resolver, err := inbound.NewTLSResolver(dir)
	if err != nil {
		t.Fatalf("NewTLSResolver: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.pem")
	if err := os.WriteFile(outside, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		ref  inbound.TLSRef
	}{
		{"absolute path", inbound.TLSRef{CertificateRef: outside, KeyRef: outside}},
		{"parent traversal", inbound.TLSRef{CertificateRef: "../../etc/passwd", KeyRef: "key.pem"}},
		{"separator", inbound.TLSRef{CertificateRef: "sub/cert.pem", KeyRef: "key.pem"}},
		{"dot", inbound.TLSRef{CertificateRef: ".", KeyRef: "key.pem"}},
		{"empty key", inbound.TLSRef{CertificateRef: "cert.pem"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolver.Resolve(tc.ref); err == nil {
				t.Fatalf("Resolve(%+v) accepted an unsafe reference", tc.ref)
			}
		})
	}
}

func TestTLSResolverRequiresAnExistingMatchingPair(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	resolver, err := inbound.NewTLSResolver(dir)
	if err != nil {
		t.Fatalf("NewTLSResolver: %v", err)
	}
	certName, _ := writeCertificate(t, dir, "one.example")
	_, otherKey := writeCertificate(t, dir, "two.example")
	if _, err := resolver.Resolve(inbound.TLSRef{CertificateRef: certName, KeyRef: otherKey}); err == nil {
		t.Fatal("Resolve accepted a mismatched certificate/key pair")
	}
	if _, err := resolver.Resolve(inbound.TLSRef{CertificateRef: "missing.pem", KeyRef: "missing.key"}); err == nil {
		t.Fatal("Resolve accepted missing TLS files")
	}
	certName, keyName := writeCertificate(t, dir, "good.example")
	resolved, err := resolver.Resolve(inbound.TLSRef{CertificateRef: certName, KeyRef: keyName})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.CertificateFile != filepath.Join(dir, certName) || resolved.KeyFile != filepath.Join(dir, keyName) {
		t.Fatalf("resolved = %+v", resolved)
	}
}

func TestCreateInboundRejectsAStaleEpochRevision(t *testing.T) {
	e := newEnv(t)
	lease, err := coordination.NewCoordinator(e.db).Acquire(context.Background(), "node-1",
		coordination.OwnerDesiredWrite, "other-writer", 30*time.Second)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer func() { _ = lease.Release(context.Background()) }()
	start := time.Now()
	_, err = e.service.Create(context.Background(), inbound.CreateRequest{
		NodeID: "node-1", Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
		ListenAddress: "0.0.0.0", Port: 8443, Enabled: true, TLS: e.tlsRef(t, "example.com"),
	})
	if !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("Create error = %v, want ErrLeaseHeld", err)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("the service did not wait for the short lease: %s", elapsed)
	}
	var count int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM inbounds`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 || e.generation(t) != 0 {
		t.Fatalf("held lease left %d inbounds and generation %d", count, e.generation(t))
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

var _ = strconv.Itoa
