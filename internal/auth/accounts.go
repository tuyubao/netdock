package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"netdock/internal/core"
	"netdock/internal/database"
)

func (r *AdminRepository) ResetPassword(ctx context.Context, actor *Admin, targetID, username, password string) (*Admin, error) {
	const op = "auth.AdminRepository.ResetPassword"
	if actor == nil || (actor.Role != RoleOwner && actor.Role != RoleAdmin) {
		return nil, core.NewError(core.ErrPermissionDenied, op, "management role required")
	}
	target, err := r.Find(ctx, targetID)
	if err != nil {
		return nil, err
	}
	username = strings.TrimSpace(username)
	if username == "" {
		username = target.Username
	}
	if err := validateAdminInput(username, password); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if actor.Role == RoleAdmin && target.Role != RoleUser {
		return nil, core.NewError(core.ErrPermissionDenied, op, "an administrator may reset only ordinary users")
	}
	hash, err := r.hasher.Hash(password)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "hash password: %v", err)
	}
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET username=?,password_hash=?,login_enabled=1,must_change_password=1,updated_at_ms=`+dbNow+` WHERE id=? AND archived_at_ms IS NULL`, username, hash, targetID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at_ms=`+dbNow+` WHERE user_id=? AND revoked_at_ms IS NULL`, targetID)
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, core.NewErrorf(ErrAdminExists, op, "the username is already taken")
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "reset password: %v", err)
	}
	return r.Find(ctx, targetID)
}

func (r *AdminRepository) ChangePassword(ctx context.Context, targetID, currentPassword, newPassword string) error {
	const op = "auth.AdminRepository.ChangePassword"
	target, err := r.Find(ctx, targetID)
	if err != nil {
		return err
	}
	verified, err := r.Authenticate(ctx, target.Username, currentPassword)
	if err != nil || verified.ID != targetID {
		return ErrInvalidCredentials
	}
	if err := validateAdminInput(target.Username, newPassword); err != nil {
		return core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	hash, err := r.hasher.Hash(newPassword)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, op, "hash password: %v", err)
	}
	_, err = r.db.ExecContext(ctx, `UPDATE users SET password_hash=?,must_change_password=0,updated_at_ms=`+dbNow+` WHERE id=?`, hash, targetID)
	return err
}

func (r *AdminRepository) UpdateAccount(ctx context.Context, actor *Admin, targetID, username, displayName string, role Role) (*Admin, error) {
	const op = "auth.AdminRepository.UpdateAccount"
	if actor == nil || (actor.Role != RoleOwner && actor.Role != RoleAdmin) {
		return nil, core.NewError(core.ErrPermissionDenied, op, "management role required")
	}
	target, err := r.Find(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if target.Role == RoleOwner && (actor.ID != target.ID || role != RoleOwner) {
		return nil, ErrLastOwner
	}
	if actor.Role == RoleAdmin && (target.Role != RoleUser || role != RoleUser) {
		return nil, core.NewError(core.ErrPermissionDenied, op, "administrator may edit only ordinary users")
	}
	if role == RoleOwner && target.Role != RoleOwner {
		return nil, ErrLastOwner
	}
	if !role.Valid() {
		return nil, ErrInvalidRole
	}
	username = strings.TrimSpace(username)
	displayName = strings.TrimSpace(displayName)
	if username == "" || displayName == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "username and display name are required")
	}
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET username=?,display_name=?,role=?,updated_at_ms=`+dbNow+` WHERE id=? AND archived_at_ms IS NULL`, username, displayName, string(role), targetID); err != nil {
			return err
		}
		if role == RoleAdmin {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO admins(id,username,password_hash,role,created_at_ms,updated_at_ms) SELECT id,username,password_hash,'ADMIN',created_at_ms,updated_at_ms FROM users WHERE id=?`, targetID)
			return err
		}
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrAdminExists
		}
		return nil, err
	}
	return r.Find(ctx, targetID)
}

func (r *AdminRepository) Archive(ctx context.Context, actor *Admin, targetID string) error {
	const op = "auth.AdminRepository.Archive"
	if actor == nil || (actor.Role != RoleOwner && actor.Role != RoleAdmin) {
		return core.NewError(core.ErrPermissionDenied, op, "management role required")
	}
	if actor.ID == targetID {
		return ErrLastOwner
	}
	target, err := r.Find(ctx, targetID)
	if err != nil {
		return err
	}
	if target.Role == RoleOwner {
		return ErrLastOwner
	}
	if actor.Role == RoleAdmin && target.Role != RoleUser {
		return core.NewError(core.ErrPermissionDenied, op, "administrator may archive only ordinary users")
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET archived_at_ms=`+dbNow+`,archived_by_user_id=?,login_enabled=0,updated_at_ms=`+dbNow+` WHERE id=?`, actor.ID, targetID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_sessions SET revoked_at_ms=`+dbNow+` WHERE user_id=? AND revoked_at_ms IS NULL`, targetID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE subscription_tokens SET revoked_at_ms=COALESCE(revoked_at_ms,`+dbNow+`) WHERE user_id=?`, targetID)
		return err
	})
}

func IsInvalidCredentials(err error) bool { return errors.Is(err, ErrInvalidCredentials) }
