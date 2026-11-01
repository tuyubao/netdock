package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/hkdf"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/database"
)

const enrollmentInfo = "netdock/agent/enrollment/v1"

// EnrollmentService owns one-time enrollment, certificate issuance, renewal,
// revocation and peer authentication.
type EnrollmentService struct {
	db     *sql.DB
	ca     *CA
	macKey []byte
	now    func() time.Time
}

// NewEnrollmentService returns an enrollment service.
func NewEnrollmentService(db *sql.DB, ca *CA, masterKey []byte, now func() time.Time) (*EnrollmentService, error) {
	if db == nil || ca == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "control.NewEnrollmentService", "database and CA are required")
	}
	if len(masterKey) != 32 {
		return nil, core.NewError(core.ErrInvalidArgument, "control.NewEnrollmentService", "master key must be 32 bytes")
	}
	reader := hkdf.New(sha256.New, masterKey, nil, []byte(enrollmentInfo))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, core.NewErrorf(core.ErrInternal, "control.NewEnrollmentService", "derive token key: %v", err)
	}
	if now == nil {
		now = time.Now
	}
	return &EnrollmentService{db: db, ca: ca, macKey: key, now: now}, nil
}

// CreateToken issues a one-time, short-lived enrollment token. The plaintext
// is returned exactly once.
func (s *EnrollmentService) CreateToken(ctx context.Context, nodeID, label string, ttl time.Duration, adminID string) (*EnrollmentToken, string, error) {
	const op = "control.EnrollmentService.CreateToken"
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, "", core.NewError(core.ErrInvalidArgument, op, "node_id is required")
	}
	if ttl <= 0 {
		ttl = DefaultEnrollmentTTL
	}
	if ttl > MaxEnrollmentTTL {
		ttl = MaxEnrollmentTTL
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE id = ?`, nodeID).Scan(&exists); err != nil {
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "read node: %v", err)
	}
	if exists == 0 {
		return nil, "", ErrNodeNotFound
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", core.NewErrorf(core.ErrInternal, op, "generate token: %v", err)
	}
	plaintext := base64.RawURLEncoding.EncodeToString(raw)
	token := &EnrollmentToken{ID: ulid.Make().String(), NodeID: nodeID,
		Label: strings.TrimSpace(label), CreatedAtMs: s.now().UnixMilli(),
		ExpiresAtMs: s.now().Add(ttl).UnixMilli()}
	var admin any
	if strings.TrimSpace(adminID) != "" {
		admin = adminID
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_enrollment_tokens
			(id, node_id, token_hmac, label, created_by_admin_id, created_at_ms, expires_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		token.ID, token.NodeID, s.hmac(plaintext), token.Label, admin,
		token.CreatedAtMs, token.ExpiresAtMs); err != nil {
		return nil, "", core.NewErrorf(core.ErrUnavailable, op, "store token: %v", err)
	}
	return token, plaintext, nil
}

// ListTokens returns exactly one page of metadata.
func (s *EnrollmentService) ListTokens(ctx context.Context, nodeID string) ([]EnrollmentToken, error) {
	const op = "control.EnrollmentService.ListTokens"
	query := `
		SELECT id, node_id, label, created_at_ms, expires_at_ms, used_at_ms, revoked_at_ms
		FROM agent_enrollment_tokens`
	args := []any{}
	if strings.TrimSpace(nodeID) != "" {
		query += ` WHERE node_id = ?`
		args = append(args, nodeID)
	}
	query += ` ORDER BY created_at_ms DESC LIMIT 100`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read tokens: %v", err)
	}
	defer rows.Close()
	out := []EnrollmentToken{}
	for rows.Next() {
		var token EnrollmentToken
		var used, revoked sql.NullInt64
		if err := rows.Scan(&token.ID, &token.NodeID, &token.Label, &token.CreatedAtMs,
			&token.ExpiresAtMs, &used, &revoked); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan token: %v", err)
		}
		if used.Valid {
			token.UsedAtMs = &used.Int64
		}
		if revoked.Valid {
			token.RevokedAtMs = &revoked.Int64
		}
		out = append(out, token)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read tokens: %v", err)
	}
	return out, nil
}

// RevokeToken invalidates an unused enrollment token.
func (s *EnrollmentService) RevokeToken(ctx context.Context, tokenID string) error {
	const op = "control.EnrollmentService.RevokeToken"
	result, err := s.db.ExecContext(ctx, `
		UPDATE agent_enrollment_tokens SET revoked_at_ms = ?
		WHERE id = ? AND used_at_ms IS NULL AND revoked_at_ms IS NULL`,
		s.now().UnixMilli(), tokenID)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "revoke token: %v", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrEnrollmentNotFound
	}
	return nil
}

// Enroll consumes a token and issues the first client certificate.
func (s *EnrollmentService) Enroll(ctx context.Context, nodeID, plaintext string, csrPEM []byte) (*CertificateBundle, error) {
	const op = "control.EnrollmentService.Enroll"
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" || strings.TrimSpace(plaintext) == "" {
		return nil, ErrEnrollmentNotFound
	}
	var bundle *CertificateBundle
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		fingerprint := s.hmac(plaintext)
		var (
			tokenID string
			stored  string
			expires int64
			used    sql.NullInt64
			revoked sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `
			SELECT id, token_hmac, expires_at_ms, used_at_ms, revoked_at_ms
			FROM agent_enrollment_tokens WHERE node_id = ? AND token_hmac = ?`,
			nodeID, fingerprint).Scan(&tokenID, &stored, &expires, &used, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEnrollmentNotFound
		}
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(stored), []byte(fingerprint)) != 1 ||
			used.Valid || revoked.Valid || expires <= s.now().UnixMilli() {
			return ErrEnrollmentNotFound
		}
		certPEM, serial, notAfter, err := s.ca.SignClientCSR(csrPEM, nodeID, DefaultAgentCertTTL)
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		certID := ulid.Make().String()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_certificates
				(id, node_id, serial_hex, subject_uri, not_before_ms, not_after_ms, issued_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			certID, nodeID, serial, agentproto.NodeURI(nodeID), now, notAfter, now); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_enrollment_tokens SET used_at_ms = ?
			WHERE id = ? AND used_at_ms IS NULL AND revoked_at_ms IS NULL`, now, tokenID)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrEnrollmentNotFound
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET agent_managed = 1, agent_status = 'OFFLINE',
				updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
			WHERE id = ? AND agent_status != 'REVOKED'`, nodeID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_state (node_id) VALUES (?)`, nodeID); err != nil {
			return err
		}
		bundle = &CertificateBundle{CertificatePEM: string(certPEM), CAPEM: string(s.ca.CertificatePEM()),
			Serial: serial, NotAfterMs: notAfter, NodeID: nodeID}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrEnrollmentNotFound) {
			return nil, ErrEnrollmentNotFound
		}
		if core.ClassOf(err) != nil {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "enroll node: %v", err)
	}
	return bundle, nil
}

// Renew rotates a certificate over an authenticated mTLS channel.
func (s *EnrollmentService) Renew(ctx context.Context, nodeID, currentSerial string, csrPEM []byte) (*CertificateBundle, error) {
	const op = "control.EnrollmentService.Renew"
	certPEM, serial, notAfter, err := s.ca.SignClientCSR(csrPEM, nodeID, DefaultAgentCertTTL)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	certID := ulid.Make().String()
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM agent_certificates
			WHERE node_id = ? AND serial_hex = ? AND revoked_at_ms IS NULL`,
			nodeID, currentSerial).Scan(&active); err != nil {
			return err
		}
		if active != 1 {
			return ErrAgentUnauthorized
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_certificates
				(id, node_id, serial_hex, subject_uri, not_before_ms, not_after_ms, issued_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			certID, nodeID, serial, agentproto.NodeURI(nodeID), now, notAfter, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_certificates SET superseded_by = ?
			WHERE node_id = ? AND serial_hex = ? AND revoked_at_ms IS NULL`,
			certID, nodeID, currentSerial); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrAgentUnauthorized) {
			return nil, ErrAgentUnauthorized
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "renew certificate: %v", err)
	}
	return &CertificateBundle{CertificatePEM: string(certPEM), CAPEM: string(s.ca.CertificatePEM()),
		Serial: serial, NotAfterMs: notAfter, NodeID: nodeID}, nil
}

// Authenticate validates a certificate that the TLS layer already verified
// against the dedicated CA.
func (s *EnrollmentService) Authenticate(ctx context.Context, leafSerial string) (*AgentIdentity, error) {
	const op = "control.EnrollmentService.Authenticate"
	var (
		nodeID, serial, status string
		notAfter               int64
		revoked                sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT c.node_id, c.serial_hex, c.not_after_ms, c.revoked_at_ms, n.agent_status
		FROM agent_certificates c JOIN nodes n ON n.id = c.node_id
		WHERE c.serial_hex = ?`, leafSerial).Scan(&nodeID, &serial, &notAfter, &revoked, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentUnauthorized
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read certificate: %v", err)
	}
	if revoked.Valid || status == "REVOKED" || notAfter <= s.now().UnixMilli() {
		return nil, ErrAgentUnauthorized
	}
	return &AgentIdentity{NodeID: nodeID, Serial: serial, NotAfterMs: notAfter}, nil
}

// RevokeNode revokes every active certificate of a node.
func (s *EnrollmentService) RevokeNode(ctx context.Context, nodeID, reason string) (int64, error) {
	const op = "control.EnrollmentService.RevokeNode"
	now := s.now().UnixMilli()
	var changed int64
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_certificates SET revoked_at_ms = ?, revoke_reason = ?
			WHERE node_id = ? AND revoked_at_ms IS NULL`, now, reason, nodeID)
		if err != nil {
			return err
		}
		changed, _ = result.RowsAffected()
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET agent_status = 'REVOKED',
				updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
			WHERE id = ?`, nodeID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "revoke node: %v", err)
	}
	return changed, nil
}

// RevokeSerial revokes one certificate. The node is marked REVOKED only when
// no active certificate remains.
func (s *EnrollmentService) RevokeSerial(ctx context.Context, nodeID, serial, reason string) error {
	const op = "control.EnrollmentService.RevokeSerial"
	now := s.now().UnixMilli()
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_certificates SET revoked_at_ms = ?, revoke_reason = ?
			WHERE node_id = ? AND serial_hex = ? AND revoked_at_ms IS NULL`,
			now, reason, nodeID, serial)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrCertificateNotFound
		}
		var active int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM agent_certificates
			WHERE node_id = ? AND revoked_at_ms IS NULL AND not_after_ms > ?`,
			nodeID, now).Scan(&active); err != nil {
			return err
		}
		if active == 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE nodes SET agent_status = 'REVOKED',
					updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
				WHERE id = ?`, nodeID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrCertificateNotFound) {
			return ErrCertificateNotFound
		}
		return core.NewErrorf(core.ErrUnavailable, op, "revoke certificate: %v", err)
	}
	return nil
}

// ListCertificates returns certificate metadata for a node.
func (s *EnrollmentService) ListCertificates(ctx context.Context, nodeID string) ([]Certificate, error) {
	const op = "control.EnrollmentService.ListCertificates"
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, node_id, serial_hex, subject_uri, not_before_ms, not_after_ms,
		       issued_at_ms, revoked_at_ms, COALESCE(revoke_reason,''), COALESCE(superseded_by,'')
		FROM agent_certificates WHERE node_id = ? ORDER BY issued_at_ms DESC LIMIT 100`, nodeID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read certificates: %v", err)
	}
	defer rows.Close()
	out := []Certificate{}
	for rows.Next() {
		var cert Certificate
		var revoked sql.NullInt64
		if err := rows.Scan(&cert.ID, &cert.NodeID, &cert.Serial, &cert.SubjectURI,
			&cert.NotBeforeMs, &cert.NotAfterMs, &cert.IssuedAtMs, &revoked,
			&cert.RevokeReason, &cert.SupersededBy); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan certificate: %v", err)
		}
		if revoked.Valid {
			cert.RevokedAtMs = &revoked.Int64
		}
		out = append(out, cert)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read certificates: %v", err)
	}
	return out, nil
}

func (s *EnrollmentService) hmac(plaintext string) string {
	mac := hmac.New(sha256.New, s.macKey)
	mac.Write([]byte(plaintext))
	return hex.EncodeToString(mac.Sum(nil))
}
