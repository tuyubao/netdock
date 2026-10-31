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

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// Admin is an authenticated administrator identity. The password hash never
// leaves the repository.
type Admin struct {
	// ID is the admin identifier.
	ID string
	// Username is the login name.
	Username string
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

// Create stores a new administrator with an Argon2id password hash.
func (r *AdminRepository) Create(ctx context.Context, username, password string) (*Admin, error) {
	const op = "auth.AdminRepository.Create"
	username = strings.TrimSpace(username)
	if err := validateAdminInput(username, password); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	hash, err := r.hasher.Hash(password)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "hash password: %v", err)
	}
	admin := &Admin{ID: ulid.Make().String(), Username: username}
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO admins (id, username, password_hash, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, `+dbNow+`, `+dbNow+`)`, admin.ID, admin.Username, hash)
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, core.NewErrorf(ErrAdminExists, op, "the username is already taken")
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "insert administrator: %v", err)
	}
	return admin, nil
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
		disabled sql.NullInt64
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, disabled_at_ms
		FROM admins WHERE username = ? COLLATE NOCASE`, strings.TrimSpace(username)).Scan(
		&admin.ID, &admin.Username, &hash, &disabled)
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
