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

// ListEpochs returns the newest epochs of a node (most recent first).
func (r *Repository) ListEpochs(ctx context.Context, nodeID string, limit int) ([]Epoch, error) {
	const op = "traffic.Repository.ListEpochs"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
		       xray_uptime_seconds, reason, integrity_status, anomaly_reason,
		       opened_at_ms, last_sampled_at_ms, incomplete_since_ms, closed_at_ms
		FROM core_epochs WHERE node_id = ?
		ORDER BY opened_at_ms DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read epochs: %v", err)
	}
	defer rows.Close()
	var epochs []Epoch
	for rows.Next() {
		epoch := Epoch{}
		if err := scanEpoch(rows, &epoch); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan epoch: %v", err)
		}
		epochs = append(epochs, epoch)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read epochs: %v", err)
	}
	return epochs, nil
}

// ListGaps returns the newest traffic gaps of a node (most recent first).
func (r *Repository) ListGaps(ctx context.Context, nodeID string, limit int) ([]Gap, error) {
	const op = "traffic.Repository.ListGaps"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, node_id, core_epoch_id, runtime_key, reason, started_at_ms,
		       ended_at_ms, last_known_counter
		FROM traffic_gaps WHERE node_id = ?
		ORDER BY started_at_ms DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read gaps: %v", err)
	}
	defer rows.Close()
	var gaps []Gap
	for rows.Next() {
		var (
			gap              Gap
			runtimeKey       sql.NullString
			endedAt          sql.NullInt64
			lastKnownCounter sql.NullInt64
		)
		if err := rows.Scan(&gap.ID, &gap.NodeID, &gap.EpochID, &runtimeKey, &gap.Reason,
			&gap.StartedAtMs, &endedAt, &lastKnownCounter); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan gap: %v", err)
		}
		if runtimeKey.Valid {
			value := runtimeKey.String
			gap.RuntimeKey = &value
		}
		if endedAt.Valid {
			value := endedAt.Int64
			gap.EndedAtMs = &value
		}
		if lastKnownCounter.Valid {
			value := lastKnownCounter.Int64
			gap.LastKnownCounter = &value
		}
		gaps = append(gaps, gap)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read gaps: %v", err)
	}
	return gaps, nil
}

// GapCounts separates historical intervals with unknown end times from recent losses.
func (r *Repository) GapCounts(ctx context.Context, nodeID string, since int64) (open, recent int, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN started_at_ms >= ? THEN 1 END)
 FROM traffic_gaps WHERE node_id = ? AND ended_at_ms IS NULL`, since, nodeID).Scan(&open, &recent)
	if err != nil {
		err = core.NewErrorf(core.ErrUnavailable, "traffic.GapCounts", "read gaps: %v", err)
	}
	return
}
