package traffic

import (
	"context"
	"database/sql"
	"errors"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
)

// CycleService owns the usage cycles of users. A cycle is the logical reset
// unit: resetting usage never touches the StatsService counters and never
// deletes ledger history, it starts a new cycle with the cumulative usage
// as its baseline.
type CycleService struct {
	repo *Repository
}

// NewCycleService returns a cycle service.
func NewCycleService(repo *Repository) *CycleService {
	return &CycleService{repo: repo}
}

// EnsureOpen opens a CREATED cycle for a user when none is open. The call
// is idempotent.
func (s *CycleService) EnsureOpen(ctx context.Context, userID string) error {
	return database.WithImmediateTx(ctx, s.repo.db, func(tx *sql.Tx) error {
		var open int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM usage_cycles WHERE user_id = ? AND ends_at_ms IS NULL`,
			userID).Scan(&open); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.EnsureOpen", "read cycles: %v", err)
		}
		if open > 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usage_cycles (id, user_id, starts_at_ms, baseline_bytes, reason, created_at_ms)
			VALUES (?, ?, `+dbNow+`, 0, 'CREATED', `+dbNow+`)`, ulid.Make().String(), userID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.EnsureOpen", "insert cycle: %v", err)
		}
		return nil
	})
}

// ResetLogical closes the open cycle of a user and opens a new one whose
// baseline is the cumulative usage at the reset time. The ledger and the
// core counters stay untouched.
func (s *CycleService) ResetLogical(ctx context.Context, userID string) (*Cycle, error) {
	var cycle *Cycle
	err := database.WithImmediateTx(ctx, s.repo.db, func(tx *sql.Tx) error {
		var openID string
		err := tx.QueryRowContext(ctx, `
			SELECT id FROM usage_cycles WHERE user_id = ? AND ends_at_ms IS NULL`,
			userID).Scan(&openID)
		if errors.Is(err, sql.ErrNoRows) {
			return core.NewErrorf(core.ErrNotFound, "traffic.CycleService.ResetLogical",
				"user %q has no open cycle", userID)
		}
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.ResetLogical", "read cycle: %v", err)
		}

		var cumulative int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(delta_bytes), 0) FROM usage_ledger
			WHERE user_id = ? AND observed_at_ms >=
			      (SELECT starts_at_ms FROM usage_cycles WHERE id = ?)`,
			userID, openID).Scan(&cumulative); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.ResetLogical", "sum usage: %v", err)
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE usage_cycles SET ends_at_ms = `+dbNow+` WHERE id = ?`, openID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.ResetLogical", "close cycle: %v", err)
		}
		cycle = &Cycle{
			ID: ulid.Make().String(), UserID: userID, BaselineBytes: cumulative,
			Reason: cycleReasonManualReset,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usage_cycles (id, user_id, starts_at_ms, baseline_bytes, reason, created_at_ms)
			VALUES (?, ?, `+dbNow+`, ?, 'MANUAL_RESET', `+dbNow+`)`,
			cycle.ID, userID, cumulative); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.ResetLogical", "insert cycle: %v", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT starts_at_ms FROM usage_cycles WHERE id = ?`, cycle.ID).Scan(&cycle.StartsAtMs); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.CycleService.ResetLogical", "read cycle: %v", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cycle, nil
}
