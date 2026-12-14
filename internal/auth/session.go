package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
)

// Session errors.
var (
	// ErrSessionInvalid marks a missing, expired, or revoked session.
	ErrSessionInvalid = errors.New("auth: session is not valid")
	// ErrCSRF marks a missing or mismatched CSRF token.
	ErrCSRF = errors.New("auth: csrf token is invalid")
)

// SessionConfig configures session issuance and cookies.
type SessionConfig struct {
	// TTL is the session lifetime.
	TTL time.Duration
	// CookieName is the session cookie name.
	CookieName string
	// Secure marks the cookie Secure (required outside local development).
	Secure bool
}

// Session is a persisted administrator session. TokenHash and CSRFHash are
// the stored hashes; the plaintext values are returned once by Create.
type Session struct {
	// ID is the session identifier.
	ID string
	// AdminID is the owning administrator.
	AdminID string
	// TokenHash is the SHA-256 of the session token.
	TokenHash string
	// CSRFHash is the SHA-256 of the CSRF token.
	CSRFHash string
	// ExpiresAtMs is the database-clock expiry time.
	ExpiresAtMs int64
}

// SessionManager issues, verifies, and revokes sessions.
type SessionManager struct {
	db         *sql.DB
	ttl        time.Duration
	cookieName string
	secure     bool
}

// DefaultSessionTTL is the session lifetime.
const DefaultSessionTTL = 12 * time.Hour

// DefaultSessionCookieName is the session cookie name.
const DefaultSessionCookieName = "netdock_session"

// csrfCookieSuffix is appended to the session cookie name. The CSRF cookie is
// deliberately readable by the console JavaScript: the token is not a bearer
// credential (the HttpOnly session cookie still authenticates the request) and
// exposing it lets a reloaded tab recover CSRF state without re-login. The
// server still stores only its hash and compares it in constant time.
const csrfCookieSuffix = "_csrf"

// NewSessionManager returns a session manager.
func NewSessionManager(db *sql.DB, cfg SessionConfig) (*SessionManager, error) {
	if db == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "auth.NewSessionManager", "database is required")
	}
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	cookieName := cfg.CookieName
	if cookieName == "" {
		cookieName = DefaultSessionCookieName
	}
	return &SessionManager{db: db, ttl: ttl, cookieName: cookieName, secure: cfg.Secure}, nil
}

// Create opens a session and returns the plaintext token and CSRF token.
// Only their hashes are persisted.
func (m *SessionManager) Create(ctx context.Context, adminID string) (*Session, string, string, error) {
	const op = "auth.SessionManager.Create"
	token, err := randomToken()
	if err != nil {
		return nil, "", "", core.NewErrorf(core.ErrInternal, op, "generate session token: %v", err)
	}
	csrf, err := randomToken()
	if err != nil {
		return nil, "", "", core.NewErrorf(core.ErrInternal, op, "generate csrf token: %v", err)
	}
	session := &Session{
		ID:          ulid.Make().String(),
		AdminID:     adminID,
		TokenHash:   hashToken(token),
		CSRFHash:    hashToken(csrf),
		ExpiresAtMs: 0,
	}
	err = database.WithImmediateTx(ctx, m.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO user_sessions
				(id, user_id, token_hash, csrf_hash, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, `+dbNow+`, `+dbNow+` + ?)`,
			session.ID, session.AdminID, session.TokenHash, session.CSRFHash,
			m.ttl.Milliseconds()); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			`SELECT expires_at_ms FROM user_sessions WHERE id = ?`, session.ID).Scan(&session.ExpiresAtMs)
	})
	if err != nil {
		return nil, "", "", core.NewErrorf(core.ErrUnavailable, op, "insert session: %v", err)
	}
	return session, token, csrf, nil
}

// Authenticate resolves a session token and refreshes its last-seen time.
// Expired and revoked sessions are rejected and never resurrected.
func (m *SessionManager) Authenticate(ctx context.Context, token string) (*Session, error) {
	const op = "auth.SessionManager.Authenticate"
	if token == "" {
		return nil, ErrSessionInvalid
	}
	var (
		session Session
		revoked sql.NullInt64
		current int64
		seen    sql.NullInt64
	)
	err := m.db.QueryRowContext(ctx, `
		SELECT id, user_id, token_hash, csrf_hash, expires_at_ms, revoked_at_ms, last_seen_at_ms,
		       `+dbNow+`
		FROM user_sessions WHERE token_hash = ?`, hashToken(token)).Scan(
		&session.ID, &session.AdminID, &session.TokenHash, &session.CSRFHash,
		&session.ExpiresAtMs, &revoked, &seen, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read session: %v", err)
	}
	if revoked.Valid || session.ExpiresAtMs <= current {
		return nil, ErrSessionInvalid
	}
	// Authentication always checks expiry and revocation. Only the activity
	// timestamp is sampled, so concurrent page reads need no writer lock.
	if seen.Valid && current-seen.Int64 < 60000 {
		return &session, nil
	}
	if _, err := m.db.ExecContext(ctx, `
        UPDATE user_sessions SET last_seen_at_ms = `+dbNow+`
        WHERE id = ? AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)`, session.ID, current-60000); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "refresh session: %v", err)
	}
	return &session, nil
}

// RevokedSessionRetention keeps revoked sessions for this long so a delayed
// request is still rejected with an auditable record; afterwards they are
// deleted.
const RevokedSessionRetention = 24 * time.Hour

// Cleanup deletes expired sessions and revoked sessions older than the
// retention window. It keeps the session table bounded.
func (m *SessionManager) Cleanup(ctx context.Context) (int64, error) {
	const op = "auth.SessionManager.Cleanup"
	result, err := m.db.ExecContext(ctx, `
		DELETE FROM user_sessions
		WHERE expires_at_ms <= `+dbNow+`
		   OR (revoked_at_ms IS NOT NULL AND revoked_at_ms <= `+dbNow+` - ?)`,
		RevokedSessionRetention.Milliseconds())
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "delete expired sessions: %v", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "count deleted sessions: %v", err)
	}
	return deleted, nil
}

// Revoke invalidates a session token immediately.
func (m *SessionManager) Revoke(ctx context.Context, token string) error {
	const op = "auth.SessionManager.Revoke"
	if token == "" {
		return nil
	}
	if _, err := m.db.ExecContext(ctx, `
		UPDATE user_sessions SET revoked_at_ms = `+dbNow+`
		WHERE token_hash = ? AND revoked_at_ms IS NULL`, hashToken(token)); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "revoke session: %v", err)
	}
	return nil
}

// ValidCSRF compares a presented CSRF token with the session hash in
// constant time.
func (m *SessionManager) ValidCSRF(session *Session, presented string) bool {
	if session == nil || presented == "" {
		return false
	}
	return subtleEqual(hashToken(presented), session.CSRFHash)
}

// CookieName returns the session cookie name.
func (m *SessionManager) CookieName() string { return m.cookieName }

// CSRFCookieName returns the CSRF cookie name.
func (m *SessionManager) CSRFCookieName() string { return m.cookieName + csrfCookieSuffix }

// Secure reports whether session cookies are marked Secure. Production
// composition must require it; the API refuses to start otherwise.
func (m *SessionManager) Secure() bool { return m.secure }

// Cookie builds the session cookie.
func (m *SessionManager) Cookie(token string) *http.Cookie {
	return &http.Cookie{
		Name:     m.cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   m.secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(m.ttl.Seconds()),
	}
}

// CSRFCookie delivers the CSRF token to the console. It is not HttpOnly so
// the same-origin console can read it; it carries no authentication power and
// must be presented together with the HttpOnly session cookie.
func (m *SessionManager) CSRFCookie(token string) *http.Cookie {
	return &http.Cookie{
		Name:     m.CSRFCookieName(),
		Value:    token,
		Path:     "/",
		HttpOnly: false,
		Secure:   m.secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(m.ttl.Seconds()),
	}
}

// ClearCookie builds the cookie that removes the session.
func (m *SessionManager) ClearCookie() *http.Cookie {
	return &http.Cookie{
		Name:     m.cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   m.secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	}
}

// ClearCSRFCookie builds the cookie that removes the CSRF token.
func (m *SessionManager) ClearCSRFCookie() *http.Cookie {
	return &http.Cookie{
		Name:     m.CSRFCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: false,
		Secure:   m.secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	}
}

// randomToken returns a 256-bit URL-safe token.
func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// hashToken returns the hex SHA-256 of a token.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// subtleEqual compares two hex digests without an early exit.
func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
