package diagnostic

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/database"
)

type fakeProbe struct {
	err error
}

func (f *fakeProbe) Probe(context.Context) error { return f.err }

func diagnosticFixture(t *testing.T) (*Service, *sql.DB) {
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
	if _, err := db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms,advertised_host)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0,'127.0.0.1')`); err != nil {
		t.Fatalf("node: %v", err)
	}
	tlsJSON := `{"enabled":true,"serverName":"localhost","certificateFile":"/tmp/c","keyFile":"/tmp/k","alpn":["h2"]}`
	if _, err := db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-1','node-1','trojan','trojan',1,'127.0.0.1',1,'{"network":"tcp","security":"tls"}',?,0,0)`, tlsJSON); err != nil {
		t.Fatalf("inbound: %v", err)
	}
	return nil, db
}

func newDiagnosticService(t *testing.T, db *sql.DB, probe StatsProbe, roots *x509.CertPool) *Service {
	t.Helper()
	service, err := NewService(ServiceConfig{
		DB: db, Stats: probe, RootCAs: roots, Timeout: 3 * time.Second, Concurrency: 4,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	return service
}

func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("key DER: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	parsed, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return certificate, pool
}

func startTLSServer(t *testing.T, certificate tls.Certificate) (net.Listener, int) {
	t.Helper()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{certificate}, NextProtos: []string{"h2"},
		MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("listen TLS: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				if tlsConn, ok := conn.(*tls.Conn); ok {
					_ = tlsConn.Handshake()
				}
				_ = conn.Close()
			}(conn)
		}
	}()
	return listener, listener.Addr().(*net.TCPAddr).Port
}

func setInboundPorts(t *testing.T, db *sql.DB, port int) {
	t.Helper()
	if _, err := db.Exec(`UPDATE inbounds SET listen_port=?, advertised_port=? WHERE id='ib-1'`, port, port); err != nil {
		t.Fatalf("set ports: %v", err)
	}
}

func TestFixedDiagnosticsSucceedAgainstControlledTargets(t *testing.T) {
	_, db := diagnosticFixture(t)
	certificate, roots := testCertificate(t)
	listener, port := startTLSServer(t, certificate)
	_ = listener
	setInboundPorts(t, db, port)
	service := newDiagnosticService(t, db, &fakeProbe{}, roots)

	dns, err := service.Run(context.Background(), "admin-1", "node-1", "", KindDNSResolve)
	if err != nil || dns.State != RunSucceeded || len(dns.Results) != 1 || !dns.Results[0].OK {
		t.Fatalf("dns = %+v, %v", dns, err)
	}
	tcp, err := service.Run(context.Background(), "admin-1", "node-1", "ib-1", KindTCPConnect)
	if err != nil || tcp.State != RunSucceeded {
		t.Fatalf("tcp = %+v, %v", tcp, err)
	}
	handshake, err := service.Run(context.Background(), "admin-1", "node-1", "ib-1", KindTLSHandshake)
	if err != nil || handshake.State != RunSucceeded {
		t.Fatalf("tls = %+v, %v", handshake, err)
	}
	if handshake.Results[0].Detail == "" {
		t.Fatal("TLS result has no detail")
	}
	canary, err := service.Run(context.Background(), "admin-1", "node-1", "ib-1", KindProtocolCanary)
	if err != nil || canary.State != RunSucceeded {
		t.Fatalf("canary = %+v, %v", canary, err)
	}
	probeResult, err := service.Run(context.Background(), "admin-1", "node-1", "", KindXrayAPIProbe)
	if err != nil || probeResult.State != RunSucceeded {
		t.Fatalf("probe = %+v, %v", probeResult, err)
	}
	history, err := service.History(context.Background(), "node-1", 20)
	if err != nil || len(history) != 5 {
		t.Fatalf("history = %+v, %v", history, err)
	}
}

func TestDiagnosticFailureTargetsAndBusy(t *testing.T) {
	_, db := diagnosticFixture(t)
	certificate, roots := testCertificate(t)
	listener, port := startTLSServer(t, certificate)
	setInboundPorts(t, db, port)
	service := newDiagnosticService(t, db, &fakeProbe{err: errors.New("down")}, roots)

	if result, err := service.Run(context.Background(), "admin-1", "node-1", "", KindXrayAPIProbe); err != nil || result.State != RunFailed || result.ErrorCode != "API_UNAVAILABLE" {
		t.Fatalf("probe failure = %+v, %v", result, err)
	}
	_ = listener.Close()
	result, err := service.Run(context.Background(), "admin-1", "node-1", "ib-1", KindTCPConnect)
	if err != nil || result.State != RunFailed || result.ErrorCode != "CONNECT_FAILED" {
		t.Fatalf("tcp failure = %+v, %v", result, err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms,advertised_host)
		VALUES ('node-2','node-2','xray','127.0.0.1:10085','ACTIVE',0,0,'localhost')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-2','node-2','other','trojan',1,'127.0.0.1',2,'{"network":"tcp","security":"tls"}','{}',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Run(context.Background(), "admin-1", "node-1", "ib-2", KindTCPConnect); !errors.Is(core.ClassOf(err), core.ErrInvalidArgument) {
		t.Fatalf("cross-node target error = %v", err)
	}
	if _, err := db.Exec(`UPDATE nodes SET advertised_host=NULL WHERE id='node-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Run(context.Background(), "admin-1", "node-1", "", KindDNSResolve); err == nil {
		t.Fatal("DNS without an advertised host was accepted")
	}
	service.sem = make(chan struct{}, 1)
	service.sem <- struct{}{}
	if _, err := service.Run(context.Background(), "admin-1", "node-1", "", KindXrayAPIProbe); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy error = %v", err)
	}
	<-service.sem
}

func TestTargetsExposeOnlyControlledMetadata(t *testing.T) {
	_, db := diagnosticFixture(t)
	service := newDiagnosticService(t, db, &fakeProbe{}, nil)
	targets, err := service.Targets(context.Background())
	if err != nil || len(targets) != 2 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	encoded, _ := json.Marshal(targets)
	if len(encoded) == 0 {
		t.Fatal("targets could not be encoded")
	}
	for _, target := range targets {
		if target.NodeID == "" || (target.InboundID != "" && target.NodeName == "") {
			t.Fatalf("target = %+v", target)
		}
	}
}
