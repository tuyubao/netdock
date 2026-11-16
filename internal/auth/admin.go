// Package auth implements administrator authentication for the Phase 1 REST
// API: Argon2id password verification (reusing the reviewed secret.Hasher),
// persisted sessions with hashed tokens and CSRF tokens, login rate limiting,
// and the Gin middleware that enforces them.
//
// The package never stores a plaintext password, session token, or CSRF
// token, and it never logs a credential. Session tokens are delivered only
// in an HttpOnly cookie; CSRF tokens only in the login response and the
// request header.
package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"netdock/internal/core"
	"netdock/internal/secret"
)

// Admin is an authenticated administrator identity. The password hash never
// leaves the repository.
type Admin struct {
	// ID is the admin identifier.
	ID string
	// Username is the login name.
	Username string
	// DisplayName is the account's human-readable name.
	DisplayName string
	// Role is OWNER, ADMIN or VIEWER.
	Role Role
	// MustChangePassword gates the application until a temporary password is replaced.
	MustChangePassword bool
	// DisabledAtMs is set when the account is disabled.
	DisabledAtMs *int64
	// CreatedAtMs and UpdatedAtMs come from the database clock.
	CreatedAtMs, UpdatedAtMs int64
}

// Error classes of the auth package.
var (
	// ErrInvalidCredentials is deliberately generic: it never reveals
	// whether the username exists or the password was wrong.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrAdminExists marks a duplicate username.
	ErrAdminExists = errors.New("auth: administrator already exists")
	// ErrInvalidAdminInput marks an unusable username or password.
	ErrInvalidAdminInput = errors.New("auth: invalid administrator input")
	// ErrInvalidRole marks an unknown role.
	ErrInvalidRole = errors.New("auth: invalid administrator role")
	// ErrLastOwner marks a demotion or deletion that would leave no active
	// OWNER.
	ErrLastOwner = errors.New("auth: the last owner cannot be removed or demoted")
	// ErrAdminNotFound marks an unknown administrator.
	ErrAdminNotFound = errors.New("auth: administrator not found")
)

const (
	// MinPasswordLength is the minimum accepted administrator password
	// length. It applies at creation time only.
	MinPasswordLength = 12
	// MaxPasswordLength bounds the hashing cost of a hostile input.
	MaxPasswordLength = 1024
	// MaxUsernameLength bounds the stored login name.
	MaxUsernameLength = 128
)

// AdminRepository persists administrators and verifies passwords with the
// Task 3 Argon2id hasher.
type AdminRepository struct {
	db     *sql.DB
	hasher *secret.Hasher
	// dummyHash keeps the verification path constant-ish for unknown users,
	// so login timing does not disclose whether a username exists.
	dummyHash string
}

// NewAdminRepository returns a repository. The dummy hash is derived once
// from a random value; it is not a credential.
func NewAdminRepository(db *sql.DB, hasher *secret.Hasher) (*AdminRepository, error) {
	if db == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "auth.NewAdminRepository", "database is required")
	}
	if hasher == nil {
		hasher = secret.NewHasher()
	}
	dummy, err := hasher.Hash("netdock-dummy-password-not-a-credential")
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, "auth.NewAdminRepository", "build the verification dummy: %v", err)
	}
	return &AdminRepository{db: db, hasher: hasher, dummyHash: dummy}, nil
}

// Create stores a new OWNER administrator. It is the bootstrap entry used by
// the netdock CLI; the management API uses CreateWithRole.
func (r *AdminRepository) Create(ctx context.Context, username, password string) (*Admin, error) {
	return r.CreateWithRole(ctx, username, password, RoleOwner)
}

// Authenticate verifies a username and password. Unknown users, wrong
// passwords, and disabled administrators all return the same generic error.
func (r *AdminRepository) Authenticate(ctx context.Context, username, password string) (*Admin, error) {
	const op = "auth.AdminRepository.Authenticate"
	if password == "" || len(password) > MaxPasswordLength {
		// Still pay the verification cost for an empty/oversized input so the
		// rejection path does not short-circuit visibly.
		_ = r.hasher.Verify("netdock-invalid-input", r.dummyHash)
		return nil, ErrInvalidCredentials
	}
	var (
		admin    Admin
		hash     string
		role     string
		disabled sql.NullInt64
	)
	var mustChange int
	err := r.db.QueryRowContext(ctx, `
		SELECT id, username, display_name, password_hash, role, archived_at_ms, must_change_password
		FROM users WHERE username = ? COLLATE NOCASE AND login_enabled = 1`, strings.TrimSpace(username)).Scan(
		&admin.ID, &admin.Username, &admin.DisplayName, &hash, &role, &disabled, &mustChange)
	if errors.Is(err, sql.ErrNoRows) {
		_ = r.hasher.Verify(password, r.dummyHash)
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read administrator: %v", err)
	}
	if verifyErr := r.hasher.Verify(password, hash); verifyErr != nil {
		return nil, ErrInvalidCredentials
	}
	if disabled.Valid {
		return nil, ErrInvalidCredentials
	}
	admin.Role = Role(role)
	admin.MustChangePassword = mustChange != 0
	return &admin, nil
}

// validateAdminInput checks the creation input.
func validateAdminInput(username, password string) error {
	if username == "" {
		return errors.New("username is required")
	}
	if len(username) > MaxUsernameLength {
		return fmt.Errorf("username must be at most %d bytes", MaxUsernameLength)
	}
	if strings.ContainsAny(username, " \t\r\n") {
		return errors.New("username must not contain whitespace")
	}
	if len(password) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d bytes", MinPasswordLength)
	}
	if len(password) > MaxPasswordLength {
		return fmt.Errorf("password must be at most %d bytes", MaxPasswordLength)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// dbNow is the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`
