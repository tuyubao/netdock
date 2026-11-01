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
	"math/big"
	"net/url"
	"strings"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/secret"
)

const agentCAAAD = "netdock/agent-ca/v1"

// CA is the dedicated Agent client-certificate authority.
type CA struct {
	db      *sql.DB
	keyring *secret.Keyring
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
	pool    *x509.CertPool
	now     func() time.Time
}

// LoadOrCreateCA loads the CA or creates it on first use. The private key is
// encrypted by the active keyring and never leaves this process.
func LoadOrCreateCA(ctx context.Context, db *sql.DB, keyring *secret.Keyring, now func() time.Time) (*CA, error) {
	if db == nil || keyring == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "control.LoadOrCreateCA", "database and keyring are required")
	}
	if now == nil {
		now = time.Now
	}
	ca := &CA{db: db, keyring: keyring, now: now}
	if err := ca.load(ctx); err == nil {
		return ca, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := ca.create(ctx); err != nil {
		if errors.Is(err, errCARace) {
			if err := ca.load(ctx); err != nil {
				return nil, err
			}
			return ca, nil
		}
		return nil, err
	}
	return ca, nil
}

var errCARace = errors.New("control: agent CA was created concurrently")

func (c *CA) create(ctx context.Context) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "generate CA key: %v", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "generate CA serial: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "NetDock Agent CA"},
		NotBefore:             c.now().Add(-5 * time.Minute),
		NotAfter:              c.now().AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "create CA certificate: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "parse CA certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "marshal CA key: %v", err)
	}
	active, err := c.keyring.Active()
	if err != nil {
		return err
	}
	ciphertext, nonce, err := active.Seal(keyDER, []byte(agentCAAAD))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.create", "encrypt CA key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	_, err = c.db.ExecContext(ctx, `
		INSERT INTO agent_ca (id, cert_pem, key_ciphertext, key_nonce, key_version, created_at_ms)
		VALUES ('default', ?, ?, ?, ?, ?)`,
		string(certPEM), ciphertext, nonce, active.KeyVersion(), c.now().UnixMilli())
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			return errCARace
		}
		return core.NewErrorf(core.ErrUnavailable, "control.CA.create", "store CA: %v", err)
	}
	return c.setState(parsed, key, certPEM)
}

func (c *CA) load(ctx context.Context) error {
	var certPEM string
	var ciphertext, nonce []byte
	var keyVersion int
	err := c.db.QueryRowContext(ctx, `
		SELECT cert_pem, key_ciphertext, key_nonce, key_version
		FROM agent_ca WHERE id = 'default'`).Scan(&certPEM, &ciphertext, &nonce, &keyVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "control.CA.load", "read CA: %v", err)
	}
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return core.NewError(core.ErrInternal, "control.CA.load", "stored CA certificate is not PEM")
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.load", "parse CA certificate: %v", err)
	}
	cipher, err := c.keyring.For(keyVersion)
	if err != nil {
		return err
	}
	keyDER, err := cipher.Open(ciphertext, nonce, []byte(agentCAAAD))
	if err != nil {
		return core.NewError(core.ErrInternal, "control.CA.load", "decrypt CA key")
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "control.CA.load", "parse CA key: %v", err)
	}
	key, ok := parsedKey.(*ecdsa.PrivateKey)
	if !ok {
		return core.NewError(core.ErrInternal, "control.CA.load", "CA key is not ECDSA")
	}
	return c.setState(parsed, key, []byte(certPEM))
}

func (c *CA) setState(cert *x509.Certificate, key *ecdsa.PrivateKey, certPEM []byte) error {
	if !c.wasValidAt(cert) {
		return core.NewError(core.ErrUnavailable, "control.CA.setState", "the Agent CA certificate is not currently valid")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	c.cert, c.key, c.certPEM, c.pool = cert, key, certPEM, pool
	return nil
}

func (c *CA) wasValidAt(cert *x509.Certificate) bool {
	now := c.now()
	return !now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}

// Pool returns the trust pool used for Agent client certificates.
func (c *CA) Pool() *x509.CertPool { return c.pool }

// CertificatePEM returns the CA certificate delivered to Agents.
func (c *CA) CertificatePEM() []byte { return append([]byte(nil), c.certPEM...) }

// SignClientCSR issues a short-lived client certificate bound to nodeID.
func (c *CA) SignClientCSR(csrPEM []byte, nodeID string, ttl time.Duration) ([]byte, string, int64, error) {
	const op = "control.CA.SignClientCSR"
	if strings.TrimSpace(nodeID) == "" {
		return nil, "", 0, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, "", 0, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidCSR)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, "", 0, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidCSR)
	}
	if len(csr.DNSNames) > 0 || len(csr.EmailAddresses) > 0 || len(csr.IPAddresses) > 0 {
		return nil, "", 0, core.NewErrorf(core.ErrInvalidArgument, op, "%v: unexpected SAN types", ErrInvalidCSR)
	}
	if len(csr.URIs) != 1 || csr.URIs[0].String() != agentproto.NodeURI(nodeID) {
		return nil, "", 0, core.NewErrorf(core.ErrInvalidArgument, op, "%v: URI SAN must equal the node binding", ErrInvalidCSR)
	}
	if !acceptablePublicKey(csr.PublicKey) {
		return nil, "", 0, core.NewErrorf(core.ErrInvalidArgument, op, "%v: unsupported key", ErrInvalidCSR)
	}
	if ttl <= 0 || ttl > DefaultAgentCertTTL {
		ttl = DefaultAgentCertTTL
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, "", 0, core.NewErrorf(core.ErrInternal, op, "generate serial: %v", err)
	}
	notBefore := c.now().Add(-5 * time.Minute)
	notAfter := c.now().Add(ttl)
	if notAfter.After(c.cert.NotAfter) {
		notAfter = c.cert.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: nodeID},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{{Scheme: "netdock", Host: "node", Path: "/" + nodeID}},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, c.cert, csr.PublicKey, c.key)
	if err != nil {
		return nil, "", 0, core.NewErrorf(core.ErrInternal, op, "sign certificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return certPEM, strings.ToLower(serial.Text(16)), notAfter.UnixMilli(), nil
}

func acceptablePublicKey(key any) bool {
	switch typed := key.(type) {
	case *ecdsa.PublicKey:
		return typed.Curve == elliptic.P256() || typed.Curve == elliptic.P384()
	case interface{ Size() int }:
		return typed.Size()*8 >= 2048
	default:
		return false
	}
}

func randomSerial() (*big.Int, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	raw[0] &= 0x7f
	if raw[0] == 0 {
		raw[0] = 1
	}
	return new(big.Int).SetBytes(raw), nil
}

// SerialFromCertificate returns the canonical serial hex.
func SerialFromCertificate(cert *x509.Certificate) string {
	return strings.ToLower(cert.SerialNumber.Text(16))
}

// NodeIDFromCertificate extracts the single netdock node URI binding.
func NodeIDFromCertificate(cert *x509.Certificate) (string, error) {
	if cert == nil || len(cert.URIs) != 1 {
		return "", ErrAgentUnauthorized
	}
	uri := cert.URIs[0]
	if uri.Scheme != "netdock" || uri.Host != "node" || !strings.HasPrefix(uri.Path, "/") {
		return "", ErrAgentUnauthorized
	}
	nodeID := strings.TrimPrefix(uri.Path, "/")
	if nodeID == "" || strings.Contains(nodeID, "/") {
		return "", ErrAgentUnauthorized
	}
	return nodeID, nil
}
