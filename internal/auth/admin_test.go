package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/database"
	"netdock/internal/secret"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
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

func newAdminRepo(t *testing.T, db *sql.DB) *AdminRepository {
	t.Helper()
	repo, err := NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		t.Fatalf("NewAdminRepository: %v", err)
	}
	return repo
}

func TestCreateAndAuthenticate(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	authenticated, err := repo.Authenticate(context.Background(), "Alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if authenticated.ID != admin.ID {
		t.Fatalf("authenticated admin = %q, want %q", authenticated.ID, admin.ID)
	}
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM admins WHERE id = ?`, admin.ID).Scan(&hash); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if hash == "correct horse battery staple" {
		t.Fatal("the password is stored in plaintext")
	}
}

func TestWrongPasswordAndUnknownUserAreIndistinguishable(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	if _, err := repo.Create(context.Background(), "alice", "correct horse battery staple"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := repo.Authenticate(context.Background(), "alice", "wrong password value"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password error = %v, want %v", err, ErrInvalidCredentials)
	}
	if _, err := repo.Authenticate(context.Background(), "nobody", "whatever password value"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user error = %v, want %v", err, ErrInvalidCredentials)
	}
}

func TestOrdinaryUnifiedUserCanAuthenticate(t *testing.T) {
	db := testDB(t)
	hasher := secret.NewHasher()
	hash, err := hasher.Hash("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (id,display_name,status,username,password_hash,role,login_enabled,must_change_password,created_at_ms,updated_at_ms) VALUES ('u1','Alice','ACTIVE','alice',?,'USER',1,1,1,1)`, hash); err != nil {
		t.Fatal(err)
	}
	repo := newAdminRepo(t, db)
	account, err := repo.Authenticate(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if account.ID != "u1" || account.Role != RoleUser || !account.MustChangePassword {
		t.Fatalf("account = %+v", account)
	}
}

func TestDisabledAdminCannotAuthenticate(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := db.Exec(`UPDATE users SET archived_at_ms = 1, login_enabled = 0 WHERE id = ?`, admin.ID); err != nil {
		t.Fatalf("disable admin: %v", err)
	}
	if _, err := repo.Authenticate(context.Background(), "alice", "correct horse battery staple"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("disabled admin error = %v, want %v", err, ErrInvalidCredentials)
	}
}

func TestCreateRejectsWeakOrDuplicateInput(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	if _, err := repo.Create(context.Background(), "alice", "short"); err == nil {
		t.Fatal("Create accepted a short password")
	}
	if _, err := repo.Create(context.Background(), "bad name", "correct horse battery staple"); err == nil {
		t.Fatal("Create accepted a username with whitespace")
	}
	if _, err := repo.Create(context.Background(), "alice", "correct horse battery staple"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := repo.Create(context.Background(), "alice", "another correct horse battery"); !errors.Is(err, ErrAdminExists) {
		t.Fatalf("duplicate error = %v, want %v", err, ErrAdminExists)
	}
}

func TestSessionLifecycle(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	manager, err := NewSessionManager(db, SessionConfig{TTL: time.Hour, Secure: true})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	session, token, csrf, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("session Create: %v", err)
	}
	if token == "" || csrf == "" {
		t.Fatal("the session returned an empty token")
	}
	if _, err := db.Exec("UPDATE user_sessions SET last_seen_at_ms=1 WHERE id=?", session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Authenticate(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	var seen int64
	if err := db.QueryRow("SELECT last_seen_at_ms FROM user_sessions WHERE id=?", session.ID).Scan(&seen); err != nil || seen <= 1 {
		t.Fatalf("stale activity timestamp: %v %d", err, seen)
	}
	if _, err := db.Exec("CREATE TRIGGER reject_touch BEFORE UPDATE OF last_seen_at_ms ON user_sessions BEGIN SELECT RAISE(ABORT,'unexpected write'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Authenticate(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_touch"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	var stored string
	if err := db.QueryRow(`SELECT token_hash FROM user_sessions WHERE id = ?`, session.ID).Scan(&stored); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if stored != hex.EncodeToString(sum[:]) {
		t.Fatal("the stored token is not the hash of the session token")
	}
	if stored == token {
		t.Fatal("the session token is stored in plaintext")
	}

	authenticated, err := manager.Authenticate(context.Background(), token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if authenticated.AdminID != admin.ID {
		t.Fatalf("session admin = %q, want %q", authenticated.AdminID, admin.ID)
	}
	if !manager.ValidCSRF(authenticated, csrf) {
		t.Fatal("the CSRF token was rejected")
	}
	if manager.ValidCSRF(authenticated, "wrong-csrf-token") {
		t.Fatal("an invalid CSRF token was accepted")
	}

	cookie := manager.Cookie(token)
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie flags = %+v, want HttpOnly+Secure+Strict", cookie)
	}

	if err := manager.Revoke(context.Background(), token); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := manager.Authenticate(context.Background(), token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("revoked session error = %v, want %v", err, ErrSessionInvalid)
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	manager, err := NewSessionManager(db, SessionConfig{TTL: time.Hour})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	session, token, _, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("session Create: %v", err)
	}
	if _, err := db.Exec(`UPDATE user_sessions
		SET created_at_ms = created_at_ms - 7200000, expires_at_ms = expires_at_ms - 7200000
		WHERE id = ?`, session.ID); err != nil {
		t.Fatalf("expire session: %v", err)
	}
	if _, err := manager.Authenticate(context.Background(), token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("expired session error = %v, want %v", err, ErrSessionInvalid)
	}
}

func TestLoginLimiterBoundsAttempts(t *testing.T) {
	limiter := NewLoginLimiter(2, time.Minute)
	if !limiter.Allow("ip|user") || !limiter.Allow("ip|user") {
		t.Fatal("the first two attempts were rejected")
	}
	if limiter.Allow("ip|user") {
		t.Fatal("a third attempt inside the window was allowed")
	}
	if !limiter.Allow("other-ip|user") {
		t.Fatal("another key was incorrectly limited")
	}
}

func TestCSRFIsBoundToTheSession(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	manager, err := NewSessionManager(db, SessionConfig{TTL: time.Hour})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	sessionA, _, csrfA, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("session A: %v", err)
	}
	sessionB, _, csrfB, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("session B: %v", err)
	}
	if !manager.ValidCSRF(sessionA, csrfA) || !manager.ValidCSRF(sessionB, csrfB) {
		t.Fatal("a session rejected its own CSRF token")
	}
	if manager.ValidCSRF(sessionA, csrfB) || manager.ValidCSRF(sessionB, csrfA) {
		t.Fatal("a CSRF token was accepted by another session")
	}
}

func TestSessionCleanupRemovesExpiredAndOldRevoked(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	manager, err := NewSessionManager(db, SessionConfig{TTL: time.Hour})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	active, _, _, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("active session: %v", err)
	}
	expired, _, _, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("expired session: %v", err)
	}
	oldRevoked, _, _, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("revoked session: %v", err)
	}
	if _, err := db.Exec(`UPDATE user_sessions
		SET created_at_ms = created_at_ms - 7200000, expires_at_ms = expires_at_ms - 7200000
		WHERE id = ?`, expired.ID); err != nil {
		t.Fatalf("expire session: %v", err)
	}
	if _, err := db.Exec(`UPDATE user_sessions
		SET revoked_at_ms = `+dbNow+` - 172800000
		WHERE id = ?`, oldRevoked.ID); err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	deleted, err := manager.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d sessions, want the expired and old revoked ones", deleted)
	}
	var remaining int
	if err := db.QueryRow(`SELECT COUNT(*) FROM user_sessions WHERE id = ?`, active.ID).Scan(&remaining); err != nil {
		t.Fatalf("count active: %v", err)
	}
	if remaining != 1 {
		t.Fatal("the active session was deleted")
	}
}
