package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
)

// Role is the authorization role of an administrator.
type Role string

const (
	// RoleOwner manages administrators and performs every operation.
	RoleOwner Role = "OWNER"
	// RoleAdmin performs normal management operations but cannot manage
	// administrators.
	RoleAdmin Role = "ADMIN"
	// RoleViewer performs authenticated reads only.
	RoleViewer Role = "VIEWER"
)

// Valid reports whether the role is one of the reviewed roles.
func (r Role) Valid() bool {
	switch r {
	case RoleOwner, RoleAdmin, RoleViewer:
		return true
	}
	return false
}

// CreateWithRole stores a new administrator with an explicit role and an
// Argon2id password hash.
func (r *AdminRepository) CreateWithRole(ctx context.Context, username, password string, role Role) (*Admin, error) {
	const op = "auth.AdminRepository.CreateWithRole"
	username = strings.TrimSpace(username)
	if err := validateAdminInput(username, password); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if !role.Valid() {
		return nil, core.NewErrorf(ErrInvalidRole, op, "role %q is not allowed", role)
	}
	hash, err := r.hasher.Hash(password)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "hash password: %v", err)
	}
	admin := &Admin{ID: ulid.Make().String(), Username: username, Role: role}
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO admins (id, username, password_hash, role, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, `+dbNow+`, `+dbNow+`)`,
			admin.ID, admin.Username, hash, string(role))
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, core.NewErrorf(ErrAdminExists, op, "the username is already taken")
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "insert administrator: %v", err)
	}
	found, err := r.Find(ctx, admin.ID)
	if err != nil {
		return nil, err
	}
	return found, nil
}

const adminColumns = `
	SELECT id, username, role, disabled_at_ms, created_at_ms, updated_at_ms
	FROM admins`

// Find returns one administrator without the password hash.
func (r *AdminRepository) Find(ctx context.Context, id string) (*Admin, error) {
	const op = "auth.AdminRepository.Find"
	row := r.db.QueryRowContext(ctx, adminColumns+` WHERE id = ?`, id)
	admin, err := scanAdmin(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(ErrAdminNotFound, op, "administrator %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read administrator: %v", err)
	}
	return admin, nil
}

// List returns every administrator, bounded and sorted by username.
func (r *AdminRepository) List(ctx context.Context) ([]Admin, error) {
	const op = "auth.AdminRepository.List"
	rows, err := r.db.QueryContext(ctx, adminColumns+` ORDER BY username ASC LIMIT 500`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read administrators: %v", err)
	}
	defer rows.Close()
	var admins []Admin
	for rows.Next() {
		admin, err := scanAdmin(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan administrator: %v", err)
		}
		admins = append(admins, *admin)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read administrators: %v", err)
	}
	if admins == nil {
		admins = []Admin{}
	}
	return admins, nil
}

// UpdateRole changes an administrator's role. The update runs in one IMMEDIATE
// transaction and refuses to remove the last active OWNER.
func (r *AdminRepository) UpdateRole(ctx context.Context, actorID, targetID string, role Role) (*Admin, error) {
	const op = "auth.AdminRepository.UpdateRole"
	if !role.Valid() {
		return nil, core.NewErrorf(ErrInvalidRole, op, "role %q is not allowed", role)
	}
	var updated *Admin
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		target, err := findAdminTx(ctx, tx, targetID)
		if err != nil {
			return err
		}
		if target.Role == role {
			updated = target
			return nil
		}
		if target.Role == RoleOwner && role != RoleOwner {
			owners, err := countActiveOwnersTx(ctx, tx)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return ErrLastOwner
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE admins SET role = ?, updated_at_ms = `+dbNow+` WHERE id = ?`,
			string(role), targetID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update administrator role: %v", err)
		}
		updated, err = findAdminTx(ctx, tx, targetID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// Delete removes an administrator. The deletion runs in one IMMEDIATE
// transaction and refuses to remove the last active OWNER. The session rows
// cascade through their foreign key.
func (r *AdminRepository) Delete(ctx context.Context, actorID, targetID string) error {
	const op = "auth.AdminRepository.Delete"
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		target, err := findAdminTx(ctx, tx, targetID)
		if err != nil {
			return err
		}
		if target.Role == RoleOwner {
			owners, err := countActiveOwnersTx(ctx, tx)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return ErrLastOwner
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM admins WHERE id = ?`, targetID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "delete administrator: %v", err)
		}
		return nil
	})
}

func findAdminTx(ctx context.Context, tx *sql.Tx, id string) (*Admin, error) {
	const op = "auth.findAdmin"
	row := tx.QueryRowContext(ctx, adminColumns+` WHERE id = ?`, id)
	admin, err := scanAdmin(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(ErrAdminNotFound, op, "administrator %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read administrator: %v", err)
	}
	return admin, nil
}

func countActiveOwnersTx(ctx context.Context, tx *sql.Tx) (int, error) {
	var count int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM admins WHERE role = 'OWNER' AND disabled_at_ms IS NULL`).Scan(&count); err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "auth.countOwners", "count owners: %v", err)
	}
	return count, nil
}

func scanAdmin(row interface{ Scan(...any) error }) (*Admin, error) {
	var (
		admin    Admin
		role     string
		disabled sql.NullInt64
	)
	if err := row.Scan(&admin.ID, &admin.Username, &role, &disabled,
		&admin.CreatedAtMs, &admin.UpdatedAtMs); err != nil {
		return nil, err
	}
	admin.Role = Role(role)
	if disabled.Valid {
		value := disabled.Int64
		admin.DisabledAtMs = &value
	}
	return &admin, nil
}
