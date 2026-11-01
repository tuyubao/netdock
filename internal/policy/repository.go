package policy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
)

// Repository reads policy state and persists idempotent trigger records.
type Repository struct {
	db  *sql.DB
	now func() time.Time
}

// NewRepository returns a policy repository.
func NewRepository(db *sql.DB, now func() time.Time) *Repository {
	if now == nil {
		now = time.Now
	}
	return &Repository{db: db, now: now}
}

type policyUser struct {
	ID           string
	DisplayName  string
	Status       string
	ExpiresAtMs  *int64
	LimitBytes   *int64
	ExpiryAction Action
	QuotaAction  Action
	CreatedAtMs  int64
}

func (r *Repository) loadUser(ctx context.Context, userID string) (*policyUser, error) {
	const op = "policy.Repository.loadUser"
	var user policyUser
	var expires, limit sql.NullInt64
	var expiry, quota string
	err := r.db.QueryRowContext(ctx, `
		SELECT id, display_name, status, expires_at_ms, traffic_limit_bytes,
		       expiry_action, quota_action, created_at_ms
		FROM users WHERE id = ?`, userID).Scan(&user.ID, &user.DisplayName, &user.Status,
		&expires, &limit, &expiry, &quota, &user.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read user policy: %v", err)
	}
	if expires.Valid {
		user.ExpiresAtMs = &expires.Int64
	}
	if limit.Valid {
		user.LimitBytes = &limit.Int64
	}
	user.ExpiryAction = Action(expiry)
	user.QuotaAction = Action(quota)
	return &user, nil
}

// ListUsers returns the users that have at least one policy action, bounded.
func (r *Repository) ListUsers(ctx context.Context) ([]string, error) {
	const op = "policy.Repository.ListUsers"
	rows, err := r.db.QueryContext(ctx, `
		SELECT id FROM users
		WHERE expiry_action != 'NONE' OR quota_action != 'NONE'
		ORDER BY created_at_ms ASC LIMIT 1000`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read policy users: %v", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan policy user: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read policy users: %v", err)
	}
	return ids, nil
}

// Evaluate returns the truthful policy status of one user.
func (r *Repository) Evaluate(ctx context.Context, userID string) (*Status, error) {
	const op = "policy.Repository.Evaluate"
	user, err := r.loadUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	status := &Status{
		UserID: user.ID, DisplayName: user.DisplayName, UserStatus: user.Status,
		ExpiresAtMs: user.ExpiresAtMs, TrafficLimitBytes: user.LimitBytes,
		ExpiryAction: user.ExpiryAction, QuotaAction: user.QuotaAction,
		ExpiryState: ExpiryNone, QuotaState: QuotaNone, Integrity: "UNKNOWN",
	}
	now := r.now()
	if user.ExpiryAction != ActionNone && user.ExpiresAtMs != nil {
		if *user.ExpiresAtMs <= now.UnixMilli() {
			status.ExpiryState = ExpiryDue
		} else {
			status.ExpiryState = ExpiryOK
		}
	}
	if user.QuotaAction != ActionNone {
		start := user.CreatedAtMs
		var cycleID string
		var cycleStart sql.NullInt64
		err := r.db.QueryRowContext(ctx, `
			SELECT id, starts_at_ms FROM usage_cycles
			WHERE user_id = ? AND ends_at_ms IS NULL
			ORDER BY starts_at_ms DESC LIMIT 1`, user.ID).Scan(&cycleID, &cycleStart)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "read usage cycle: %v", err)
		}
		if cycleStart.Valid {
			start = cycleStart.Int64
			status.CycleID = cycleID
		}
		status.CycleStartsAtMs = start
		var used sql.NullInt64
		if err := r.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(delta_bytes), 0) FROM usage_ledger
			WHERE user_id = ? AND observed_at_ms >= ?`, user.ID, start).Scan(&used); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "sum usage: %v", err)
		}
		status.UsedBytes = used.Int64
		gaps, err := r.overlapGaps(ctx, user.ID, start, now.UnixMilli())
		if err != nil {
			return nil, err
		}
		status.GapCount = gaps
		if gaps > 0 {
			status.Integrity = IntegrityIncomplete
			status.QuotaState = QuotaIndeterminate
		} else {
			status.Integrity = IntegrityComplete
			switch {
			case user.LimitBytes == nil:
				status.QuotaState = QuotaNone
			case status.UsedBytes >= *user.LimitBytes:
				status.QuotaState = QuotaExceeded
			default:
				status.QuotaState = QuotaOK
			}
		}
	}
	action, err := r.latestAction(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	status.LastAction = action
	return status, nil
}

// overlapGaps counts traffic gaps and incomplete epochs that overlap the
// user's accounting window on a node where the user has a credential. It
// never estimates the unknown interval.
func (r *Repository) overlapGaps(ctx context.Context, userID string, start, until int64) (int, error) {
	const op = "policy.Repository.overlapGaps"
	var gaps, epochs int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM traffic_gaps g
		WHERE g.started_at_ms <= ? AND (g.ended_at_ms IS NULL OR g.ended_at_ms >= ?)
		  AND (g.runtime_key IS NULL OR g.runtime_key IN (
		      SELECT runtime_key FROM user_credentials WHERE user_id = ?))
		  AND g.node_id IN (
		      SELECT i.node_id FROM user_credentials c
		      JOIN inbounds i ON i.id = c.inbound_id WHERE c.user_id = ?)`,
		until, start, userID, userID).Scan(&gaps)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "count traffic gaps: %v", err)
	}
	err = r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM core_epochs e
		WHERE e.integrity_status = 'INCOMPLETE'
		  AND e.opened_at_ms <= ? AND (e.closed_at_ms IS NULL OR e.closed_at_ms >= ?)
		  AND e.node_id IN (
		      SELECT i.node_id FROM user_credentials c
		      JOIN inbounds i ON i.id = c.inbound_id WHERE c.user_id = ?)`,
		until, start, userID).Scan(&epochs)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "count incomplete epochs: %v", err)
	}
	return gaps + epochs, nil
}

// UpdatePolicy patches the policy fields of a user. It does not change the
// Xray desired generation because policies are metadata, not configuration.
func (r *Repository) UpdatePolicy(ctx context.Context, userID string, update PolicyUpdate) (*Status, error) {
	const op = "policy.Repository.UpdatePolicy"
	if _, err := r.loadUser(ctx, userID); err != nil {
		return nil, err
	}
	if update.ExpiryAction != nil && !validAction(*update.ExpiryAction) {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidAction)
	}
	if update.QuotaAction != nil && !validAction(*update.QuotaAction) {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidAction)
	}
	if update.ExpiresAtMs != nil && *update.ExpiresAtMs <= r.now().UnixMilli() {
		return nil, core.NewError(core.ErrInvalidArgument, op, "expires_at_ms must be in the future")
	}
	if update.TrafficLimitBytes != nil && *update.TrafficLimitBytes < 0 {
		return nil, core.NewError(core.ErrInvalidArgument, op, "traffic_limit_bytes must not be negative")
	}
	result, err := r.db.ExecContext(ctx, `
		UPDATE users SET
			expiry_action = CASE WHEN ? THEN ? ELSE expiry_action END,
			quota_action = CASE WHEN ? THEN ? ELSE quota_action END,
			expires_at_ms = CASE WHEN ? THEN NULL WHEN ? THEN ? ELSE expires_at_ms END,
			traffic_limit_bytes = CASE WHEN ? THEN NULL WHEN ? THEN ? ELSE traffic_limit_bytes END,
			updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
		WHERE id = ?`,
		update.ExpiryAction != nil, actionValue(update.ExpiryAction),
		update.QuotaAction != nil, actionValue(update.QuotaAction),
		update.ClearExpiry, update.ExpiresAtMs != nil, nullableInt(update.ExpiresAtMs),
		update.ClearLimit, update.TrafficLimitBytes != nil, nullableInt(update.TrafficLimitBytes),
		userID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "update policy: %v", err)
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return nil, ErrUserNotFound
	}
	return r.Evaluate(ctx, userID)
}

// PolicyUpdate is the only accepted policy patch.
type PolicyUpdate struct {
	ExpiryAction      *Action
	QuotaAction       *Action
	ExpiresAtMs       *int64
	ClearExpiry       bool
	TrafficLimitBytes *int64
	ClearLimit        bool
}

func validAction(action Action) bool { return action == ActionNone || action == ActionSuspend }

func actionValue(action *Action) any {
	if action == nil {
		return nil
	}
	return string(*action)
}

func nullableInt(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func (r *Repository) latestAction(ctx context.Context, userID string) (*ActionRecord, error) {
	const op = "policy.Repository.latestAction"
	row := r.db.QueryRowContext(ctx, actionColumns+`
		WHERE user_id = ? ORDER BY updated_at_ms DESC LIMIT 1`, userID)
	action, err := scanAction(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read policy action: %v", err)
	}
	return action, nil
}

// Actions lists the bounded history of a user.
func (r *Repository) Actions(ctx context.Context, userID string, limit int) ([]ActionRecord, error) {
	const op = "policy.Repository.Actions"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, actionColumns+`
		WHERE user_id = ? ORDER BY updated_at_ms DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read policy actions: %v", err)
	}
	defer rows.Close()
	out := []ActionRecord{}
	for rows.Next() {
		action, err := scanAction(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan policy action: %v", err)
		}
		out = append(out, *action)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read policy actions: %v", err)
	}
	return out, nil
}

const actionColumns = `
	SELECT id, user_id, policy_kind, trigger_key, action, state,
	       COALESCE(usage_cycle_id, ''), attempts, COALESCE(error_code, ''),
	       details_json, created_at_ms, updated_at_ms
	FROM policy_actions`

func scanAction(row interface{ Scan(...any) error }) (*ActionRecord, error) {
	var action ActionRecord
	var kind, value string
	if err := row.Scan(&action.ID, &action.UserID, &kind, &action.TriggerKey,
		&value, &action.State, &action.UsageCycleID, &action.Attempts,
		&action.ErrorCode, &action.DetailsJSON, &action.CreatedAtMs, &action.UpdatedAtMs); err != nil {
		return nil, err
	}
	action.Kind = kind
	action.Action = Action(value)
	return &action, nil
}

// beginAction atomically claims one trigger. It returns false when another
// worker already owns or completed it.
func (r *Repository) beginAction(ctx context.Context, userID, kind, triggerKey string,
	cycleID, details string) (*ActionRecord, bool, error) {
	const op = "policy.Repository.beginAction"
	now := r.now().UnixMilli()
	id := ulid.Make().String()
	var action *ActionRecord
	proceed := false
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO policy_actions
				(id, user_id, policy_kind, trigger_key, action, state, usage_cycle_id,
				 attempts, details_json, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, 'SUSPEND', 'PENDING', ?, 0, ?, ?, ?)`,
			id, userID, kind, triggerKey, nullableString(cycleID), details, now, now); err != nil {
			return err
		}
		loaded, err := scanAction(tx.QueryRowContext(ctx,
			actionColumns+` WHERE user_id = ? AND policy_kind = ? AND trigger_key = ?`,
			userID, kind, triggerKey))
		if err != nil {
			return err
		}
		action = loaded
		switch loaded.State {
		case StateSucceeded, StateSkippedInactive:
			return nil
		case StateTriggering:
			if now-loaded.UpdatedAtMs < 2*60*1000 {
				return nil
			}
		case StateFailed, StateRetryable:
			if loaded.Attempts >= 5 {
				return nil
			}
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE policy_actions
			SET state = 'TRIGGERING', attempts = attempts + 1, updated_at_ms = ?
			WHERE id = ? AND updated_at_ms = ?`,
			now, loaded.ID, loaded.UpdatedAtMs)
		if err != nil {
			return err
		}
		changed, _ := result.RowsAffected()
		if changed != 1 {
			return nil
		}
		loaded.State = StateTriggering
		loaded.Attempts++
		loaded.UpdatedAtMs = now
		action = loaded
		proceed = true
		return nil
	})
	if err != nil {
		return nil, false, core.NewErrorf(core.ErrUnavailable, op, "claim policy action: %v", err)
	}
	return action, proceed, nil
}

func (r *Repository) finishAction(ctx context.Context, id, state, errorCode, details string) error {
	const op = "policy.Repository.finishAction"
	if _, err := r.db.ExecContext(ctx, `
		UPDATE policy_actions SET state = ?, error_code = ?, details_json = ?, updated_at_ms = ?
		WHERE id = ?`, state, nullableString(errorCode), details, r.now().UnixMilli(), id); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "finish policy action: %v", err)
	}
	return nil
}

// recordGapSkip records that a quota decision was suppressed because traffic
// is unknown. It reports whether this is the first suppression for the trigger
// so the caller only audits it once.
func (r *Repository) recordGapSkip(ctx context.Context, userID, triggerKey, cycleID, details string) (bool, error) {
	const op = "policy.Repository.recordGapSkip"
	now := r.now().UnixMilli()
	result, err := r.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO policy_actions
			(id, user_id, policy_kind, trigger_key, action, state, usage_cycle_id,
			 attempts, details_json, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'QUOTA', ?, 'SUSPEND', 'SKIPPED_GAP', ?, 0, ?, ?, ?)`,
		ulid.Make().String(), userID, triggerKey, nullableString(cycleID), details, now, now)
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, op, "record skipped quota action: %v", err)
	}
	inserted, _ := result.RowsAffected()
	if inserted == 1 {
		return true, nil
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE policy_actions SET details_json = ?, updated_at_ms = ?
		WHERE user_id = ? AND policy_kind = 'QUOTA' AND trigger_key = ?
		  AND state = 'SKIPPED_GAP'`,
		details, now, userID, triggerKey); err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, op, "refresh skipped quota action: %v", err)
	}
	return false, nil
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}
