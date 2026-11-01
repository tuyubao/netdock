package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"netdock/internal/agentproto"
)

const maxControlResponseBytes = 2 << 20

// Enroll performs one-time enrollment. The private key is generated locally
// and never leaves the Agent. The token is read from a 0600 file, used once,
// and never logged.
func Enroll(ctx context.Context, cfg Config) (*agentproto.CertificateBundle, error) {
	token, err := readEnrollmentToken(cfg.EnrollmentTokenFile)
	if err != nil {
		return nil, err
	}
	key, csrPEM, err := generateKeyAndCSR(cfg.NodeID)
	if err != nil {
		return nil, err
	}
	client, err := enrollHTTPClient(cfg)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(agentproto.EnrollRequest{
		NodeID: cfg.NodeID, Token: token, CSR: string(csrPEM),
	})
	if err != nil {
		return nil, fmt.Errorf("agent: encode enrollment: %w", err)
	}
	response, body, err := postJSON(ctx, client, cfg.ControlURL+"/agent/v1/enroll", payload, "")
	if err != nil {
		return nil, err
	}
	if response.StatusCode != 200 {
		return nil, controlError(response.StatusCode, body)
	}
	var bundle agentproto.CertificateBundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return nil, fmt.Errorf("agent: decode enrollment response: %w", err)
	}
	if bundle.NodeID != cfg.NodeID || bundle.CertificatePEM == "" || bundle.CAPEM == "" {
		return nil, fmt.Errorf("agent: enrollment response is not bound to the configured node")
	}
	if _, err := tls.X509KeyPair([]byte(bundle.CertificatePEM), pem.EncodeToMemory(&pem.Block{
		Type: "EC PRIVATE KEY", Bytes: mustECPrivateKey(key),
	})); err != nil {
		return nil, fmt.Errorf("agent: issued certificate does not match the local key")
	}
	if err := writeIdentity(cfg, key, []byte(bundle.CertificatePEM)); err != nil {
		return nil, err
	}
	return &bundle, nil
}

func readEnrollmentToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("agent: enrollment_token_file is required for enrollment")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("agent: read enrollment token: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("agent: the enrollment token file must not be group/world readable")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("agent: read enrollment token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) < 32 || len(token) > 512 {
		return "", fmt.Errorf("agent: the enrollment token is invalid")
	}
	return token, nil
}

func generateKeyAndCSR(nodeID string) (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("agent: generate key: %w", err)
	}
	uri, err := url.Parse(agentproto.NodeURI(nodeID))
	if err != nil {
		return nil, nil, fmt.Errorf("agent: build node URI: %w", err)
	}
	template := &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: nodeID},
		URIs:    []*url.URL{uri},
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		return nil, nil, fmt.Errorf("agent: create CSR: %w", err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

func mustECPrivateKey(key *ecdsa.PrivateKey) []byte {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		panic(err)
	}
	return der
}

func writeIdentity(cfg Config, key *ecdsa.PrivateKey, certPEM []byte) error {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("agent: marshal key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	dir := filepath.Dir(cfg.KeyFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("agent: create identity directory: %w", err)
	}
	if err := writeFileAtomic(cfg.KeyFile, keyPEM); err != nil {
		return err
	}
	if err := writeFileAtomic(cfg.CertFile, certPEM); err != nil {
		return err
	}
	return nil
}

func writeFileAtomic(path string, content []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".agent-*")
	if err != nil {
		return fmt.Errorf("agent: create temporary file: %w", err)
	}
	name := temp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("agent: set file mode: %w", err)
	}
	if _, err := temp.Write(content); err != nil {
		_ = temp.Close()
		return fmt.Errorf("agent: write file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("agent: sync file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("agent: close file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("agent: replace identity file: %w", err)
	}
	parent, err := os.Open(dir)
	if err == nil {
		_ = parent.Sync()
		_ = parent.Close()
	}
	return nil
}

// LoadIdentity loads and validates the local client identity.
func LoadIdentity(cfg Config) (tls.Certificate, *x509.Certificate, error) {
	certificate, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("agent: load client identity: %w", err)
	}
	if len(certificate.Certificate) == 0 {
		return tls.Certificate{}, nil, fmt.Errorf("agent: client identity has no certificate")
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("agent: parse client certificate: %w", err)
	}
	nodeID, err := controlNodeID(leaf)
	if err != nil || nodeID != cfg.NodeID {
		return tls.Certificate{}, nil, fmt.Errorf("agent: client certificate is not bound to node_id")
	}
	return certificate, leaf, nil
}

func controlNodeID(cert *x509.Certificate) (string, error) {
	if cert == nil || len(cert.URIs) != 1 {
		return "", fmt.Errorf("agent: certificate has no node URI")
	}
	uri := cert.URIs[0]
	if uri.Scheme != "netdock" || uri.Host != "node" {
		return "", fmt.Errorf("agent: certificate URI is invalid")
	}
	nodeID := strings.TrimPrefix(uri.Path, "/")
	if nodeID == "" || strings.Contains(nodeID, "/") {
		return "", fmt.Errorf("agent: certificate node binding is invalid")
	}
	return nodeID, nil
}
