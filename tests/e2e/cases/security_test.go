//go:build e2e

// Package cases contains the isolated Task 14 end-to-end checks. The build
// tag keeps them out of the normal unit/integration runs. Host-permission
// cases are intentionally absent: they require a dedicated authorized host.
package cases

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/core/xray"
)

func pinnedBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" || !filepath.IsAbs(binary) {
		t.Skip("NETDOCK_XRAY_BINARY is not set to an absolute path")
	}
	return binary
}

func throwawayCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := os.Getenv("NETDOCK_E2E_WORKDIR")
	if dir == "" {
		dir = t.TempDir()
	}
	certPath := filepath.Join(dir, "e2e-cert.pem")
	keyPath := filepath.Join(dir, "e2e-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

// TestPinnedXrayAcceptsTheRenderedConfiguration is the non-host-permission
// part of Task 14: it proves that the real pinned binary accepts the actual
// renderer output. It starts no service, opens no listener and changes no
// host state.
func TestPinnedXrayAcceptsTheRenderedConfiguration(t *testing.T) {
	binary := pinnedBinary(t)
	versionOut, err := exec.Command(binary, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("xray version: %v", err)
	}
	if !strings.Contains(string(versionOut), "26.10.21") {
		t.Fatalf("unexpected pinned binary version: %s", versionOut)
	}

	certPath, keyPath := throwawayCertificate(t)
	desired := core.DesiredConfig{
		Revision: "e2e-1",
		Inbounds: []core.DesiredInbound{{
			Tag: "trojan-tls", Protocol: core.ProtocolTrojan,
			ListenAddress: "127.0.0.1", Port: 28443, Enabled: true,
			TLS: core.TLSConfig{Enabled: true, ServerName: "example.com",
				CertificatePath: certPath, KeyPath: keyPath, ALPN: []string{"h2", "http/1.1"}},
			Users: []core.DesiredUser{{
				RuntimeKey: "nd:e2e-1", Enabled: true,
				Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "e2e-golden-secret"},
			}},
		}},
	}
	rendered, err := xray.NewRenderer().Render(desired)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	candidate := filepath.Join(os.Getenv("NETDOCK_E2E_WORKDIR"), "candidate.json")
	if err := os.WriteFile(candidate, rendered.Content, 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}
	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	report, err := validator.Validate(context.Background(), candidate, []string{"e2e-golden-secret"})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid {
		t.Fatalf("the pinned binary rejected the rendered configuration: %v", report.Errors)
	}
}
