package traffic

import (
	"context"
	"database/sql"

	"netdock/internal/core"
)

// LedgerQuery answers questions about the persisted ledger.
type LedgerQuery struct {
	db *sql.DB
}

// NewLedgerQuery returns a ledger query.
func NewLedgerQuery(db *sql.DB) *LedgerQuery {
	return &LedgerQuery{db: db}
}

// UserUsage sums the ledgered deltas of a user since the start of its open
// cycle, per direction. The sums only ever contain observable traffic.
func (q *LedgerQuery) UserUsage(ctx context.Context, userID string) (map[core.Direction]uint64, error) {
	rows, err := q.db.QueryContext(ctx, `
		SELECT direction, COALESCE(SUM(delta_bytes), 0)
		FROM usage_ledger
		WHERE user_id = ?
		  AND observed_at_ms >= COALESCE(
		      (SELECT starts_at_ms FROM usage_cycles
		       WHERE user_id = ? AND ends_at_ms IS NULL), 0)
		GROUP BY direction`, userID, userID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.LedgerQuery.UserUsage", "read ledger: %v", err)
	}
	defer rows.Close()

	usage := map[core.Direction]uint64{}
	for rows.Next() {
		var direction string
		var bytes uint64
		if err := rows.Scan(&direction, &bytes); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, "traffic.LedgerQuery.UserUsage", "scan ledger: %v", err)
		}
		usage[core.Direction(direction)] = bytes
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.LedgerQuery.UserUsage", "read ledger: %v", err)
	}
	return usage, nil
}
