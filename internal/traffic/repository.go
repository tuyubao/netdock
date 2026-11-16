package traffic

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
	"netdock/internal/database"
)

// Repository is the SQLite persistence layer of the traffic ledger. It is
// the only place that reads and writes the epoch, cursor, ledger, gap and
// cycle tables. All timestamps come from the database clock.
type Repository struct {
	db *sql.DB

	// testHookBeforeSampleCommit runs inside the sample transaction right
	// before the commit. Tests inject failures here to prove the
	// transactional boundary. It is nil in production.
	testHookBeforeSampleCommit func() error
}

// NewRepository returns a repository.
func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

// dbNow is the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`

// --- epoch persistence, used by the EpochManager ---

// findOpenEpochTx returns the OPEN epoch of a node, or nil.
func (r *Repository) findOpenEpochTx(ctx context.Context, tx *sql.Tx, nodeID string) (*Epoch, error) {
	epoch := &Epoch{}
	err := scanEpoch(tx.QueryRowContext(ctx, `
		SELECT id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
		       xray_uptime_seconds, reason, integrity_status, anomaly_reason,
		       opened_at_ms, last_sampled_at_ms, incomplete_since_ms, closed_at_ms
		FROM core_epochs WHERE node_id = ? AND integrity_status = 'OPEN'`, nodeID), epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.findOpenEpoch", "read epoch: %v", err)
	}
	return epoch, nil
}

func scanEpoch(row interface{ Scan(...any) error }, epoch *Epoch) error {
	var (
		pid             sql.NullInt64
		bootID          sql.NullString
		startTicks      sql.NullInt64
		processStarted  sql.NullInt64
		uptime          sql.NullInt64
		anomaly         sql.NullString
		lastSampled     sql.NullInt64
		incompleteSince sql.NullInt64
		closedAt        sql.NullInt64
	)
	err := row.Scan(
		&epoch.ID, &epoch.NodeID, &pid, &bootID, &startTicks, &processStarted,
		&uptime, &epoch.Reason, &epoch.Integrity, &anomaly, &epoch.OpenedAtMs,
		&lastSampled, &incompleteSince, &closedAt)
	if err != nil {
		return err
	}
	if pid.Valid {
		value := int(pid.Int64)
		epoch.PID = &value
	}
	if bootID.Valid {
		value := bootID.String
		epoch.BootID = &value
	}
	if startTicks.Valid {
		value := uint64(startTicks.Int64)
		epoch.StartTicks = &value
	}
	if processStarted.Valid {
		value := processStarted.Int64
		epoch.ProcessStartedMs = &value
	}
	if uptime.Valid {
		value := uint32(uptime.Int64)
		epoch.UptimeSeconds = &value
	}
	if anomaly.Valid {
		value := anomaly.String
		epoch.Anomaly = &value
	}
	if lastSampled.Valid {
		value := lastSampled.Int64
		epoch.LastSampledAtMs = &value
	}
	if incompleteSince.Valid {
		value := incompleteSince.Int64
		epoch.IncompleteSinceMs = &value
	}
	if closedAt.Valid {
		value := closedAt.Int64
		epoch.ClosedAtMs = &value
	}
	return nil
}

// insertEpochTx opens a new epoch. identity may be nil when nothing is
// known about the process yet.
func (r *Repository) insertEpochTx(ctx context.Context, tx *sql.Tx, nodeID, reason string, pid *int, bootID *string, startTicks *uint64, processStartedMs *int64, uptime *uint32) (*Epoch, error) {
	epoch := &Epoch{
		ID:        ulid.Make().String(),
		NodeID:    nodeID,
		Reason:    reason,
		Integrity: epochIntegrityOpen,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO core_epochs
			(id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
			 xray_uptime_seconds, reason, integrity_status, opened_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'OPEN', `+dbNow+`)`,
		epoch.ID, nodeID, pid, bootID, startTicks, processStartedMs, uptime, reason); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertEpoch", "insert epoch: %v", err)
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT opened_at_ms FROM core_epochs WHERE id = ?`, epoch.ID).Scan(&epoch.OpenedAtMs); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertEpoch", "read epoch: %v", err)
	}
	if pid != nil {
		value := *pid
		epoch.PID = &value
	}
	if bootID != nil {
		value := *bootID
		epoch.BootID = &value
	}
	if startTicks != nil {
		value := *startTicks
		epoch.StartTicks = &value
	}
	if processStartedMs != nil {
		value := *processStartedMs
		epoch.ProcessStartedMs = &value
	}
	if uptime != nil {
		value := *uptime
		epoch.UptimeSeconds = &value
	}
	return epoch, nil
}

// epochIdentityExistsTx reports whether an epoch already records this
// process identity (the node/pid/start-time triple is unique).
func (r *Repository) epochIdentityExistsTx(ctx context.Context, tx *sql.Tx, nodeID string, pid int, bootID string, startTicks uint64, processStartedMs int64) (bool, error) {
	var count int
	var err error
	if bootID != "" && startTicks > 0 {
		err = tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM core_epochs
			WHERE node_id = ? AND pid = ? AND boot_id = ? AND process_start_ticks = ?`,
			nodeID, pid, bootID, startTicks).Scan(&count)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM core_epochs
			WHERE node_id = ? AND pid = ? AND process_started_ms = ?`,
			nodeID, pid, processStartedMs).Scan(&count)
	}
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.epochIdentityExists", "read epoch identity: %v", err)
	}
	return count > 0, nil
}

// fillEpochIdentityTx records the first observed identity of an epoch.
func (r *Repository) fillEpochIdentityTx(ctx context.Context, tx *sql.Tx, epoch *Epoch, pid int, bootID string, startTicks uint64, processStartedMs int64, uptime uint32) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE core_epochs SET pid = ?, boot_id = ?, process_start_ticks = ?,
		       process_started_ms = ?, xray_uptime_seconds = ?
		WHERE id = ?`, pid, bootID, startTicks, processStartedMs, uptime, epoch.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.fillEpochIdentity", "fill epoch identity: %v", err)
	}
	epoch.PID = &pid
	epoch.BootID = &bootID
	epoch.StartTicks = &startTicks
	epoch.ProcessStartedMs = &processStartedMs
	epoch.UptimeSeconds = &uptime
	return nil
}

// closeEpochTx closes an epoch with an integrity state, an anomaly, and the
// incomplete-since marker for INCOMPLETE closes.
func (r *Repository) closeEpochTx(ctx context.Context, tx *sql.Tx, epoch *Epoch, integrity, anomaly string) error {
	var (
		incompleteSince any
		anomalyValue    any
	)
	if integrity == epochIntegrityIncomplete {
		since := epoch.OpenedAtMs
		if epoch.LastSampledAtMs != nil {
			since = *epoch.LastSampledAtMs
		}
		incompleteSince = since
		epoch.IncompleteSinceMs = &since
	}
	if anomaly != "" {
		anomalyValue = anomaly
		value := anomaly
		epoch.Anomaly = &value
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE core_epochs SET integrity_status = ?, anomaly_reason = ?,
		       incomplete_since_ms = ?, closed_at_ms = `+dbNow+`
		WHERE id = ?`, integrity, anomalyValue, incompleteSince, epoch.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.closeEpoch", "close epoch: %v", err)
	}
	epoch.Integrity = integrity
	return nil
}

// findClosedEpochByIdentityTx returns the most recent closed epoch with the
// given process identity, if any. The identity triple is unique per node, so
// a resumed same process must reuse (reopen) its epoch instead of inserting
// a conflicting one.
func (r *Repository) findClosedEpochByIdentityTx(ctx context.Context, tx *sql.Tx, nodeID string, pid int, bootID string, startTicks uint64, processStartedMs int64) (*Epoch, error) {
	query := `
		SELECT id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
		       xray_uptime_seconds, reason, integrity_status, anomaly_reason,
		       opened_at_ms, last_sampled_at_ms, incomplete_since_ms, closed_at_ms
		FROM core_epochs
		WHERE node_id = ? AND pid = ? AND closed_at_ms IS NOT NULL`
	args := []any{nodeID, pid}
	if bootID != "" && startTicks > 0 {
		query += ` AND boot_id = ? AND process_start_ticks = ?`
		args = append(args, bootID, startTicks)
	} else {
		query += ` AND process_started_ms = ?`
		args = append(args, processStartedMs)
	}
	query += ` ORDER BY closed_at_ms DESC LIMIT 1`
	epoch := &Epoch{}
	err := scanEpoch(tx.QueryRowContext(ctx, query, args...), epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.findClosedEpochByIdentity", "read epoch: %v", err)
	}
	return epoch, nil
}

// findLatestClosedEpochTx returns the most recently closed epoch of a node,
// regardless of identity.
func (r *Repository) findLatestClosedEpochTx(ctx context.Context, tx *sql.Tx, nodeID string) (*Epoch, error) {
	epoch := &Epoch{}
	err := scanEpoch(tx.QueryRowContext(ctx, `
		SELECT id, node_id, pid, boot_id, process_start_ticks, process_started_ms,
		       xray_uptime_seconds, reason, integrity_status, anomaly_reason,
		       opened_at_ms, last_sampled_at_ms, incomplete_since_ms, closed_at_ms
		FROM core_epochs WHERE node_id = ? AND closed_at_ms IS NOT NULL
		ORDER BY closed_at_ms DESC LIMIT 1`, nodeID), epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.findLatestClosedEpoch", "read epoch: %v", err)
	}
	return epoch, nil
}

// reopenEpochTx reopens a closed epoch of the same process after NetDock was
// restarted. The counters continued, so the same epoch and its cursors stay
// authoritative. Any historical gap rows remain untouched: gap facts live
// in traffic_gaps (epoch id, reason, interval, last known counter, details),
// so clearing the transient integrity/anomaly columns does not lose the
// recorded loss history. Queries must read traffic_gaps for provenance.
func (r *Repository) reopenEpochTx(ctx context.Context, tx *sql.Tx, epoch *Epoch) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE core_epochs
		SET integrity_status = 'OPEN', anomaly_reason = NULL,
		    incomplete_since_ms = NULL, closed_at_ms = NULL
		WHERE id = ?`, epoch.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.reopenEpoch", "reopen epoch: %v", err)
	}
	epoch.Integrity = epochIntegrityOpen
	epoch.Anomaly = nil
	epoch.IncompleteSinceMs = nil
	epoch.ClosedAtMs = nil
	return nil
}

// recordDowntimeGapTx records the interval between the last sample of a
// closed epoch and the first observation of a different process after a
// NetDock restart. The old process traffic in that interval is unobservable
// and is never fabricated.
func (r *Repository) recordDowntimeGapTx(ctx context.Context, tx *sql.Tx, nodeID string, newEpoch *Epoch) error {
	previous, err := r.findLatestClosedEpochTx(ctx, tx, nodeID)
	if err != nil || previous == nil || previous.ID == newEpoch.ID {
		return err
	}
	startedAt := previous.OpenedAtMs
	if previous.LastSampledAtMs != nil {
		startedAt = *previous.LastSampledAtMs
	}
	endedAt := newEpoch.OpenedAtMs
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO traffic_gaps
			(id, node_id, core_epoch_id, runtime_key, reason, started_at_ms,
			 ended_at_ms, details_json, created_at_ms)
		VALUES (?, ?, ?, NULL, 'COLLECTOR_PAUSED', ?, ?, ?, `+dbNow+`)`,
		ulid.Make().String(), nodeID, previous.ID, startedAt, endedAt,
		`{"note":"the collector was stopped while the core restarted; the interval is unobservable"}`); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.recordDowntimeGap", "insert downtime gap: %v", err)
	}
	return nil
}

// copyCursorsFromSameIdentityTx carries the cursors of the most recent
// closed epoch of the same process into a new epoch: the counters kept
// counting while NetDock was down, so the delta chain continues without
// loss and without duplication.
func (r *Repository) copyCursorsFromSameIdentityTx(ctx context.Context, tx *sql.Tx, nodeID string, target *Epoch, pid int, bootID string, startTicks uint64, processStartedMs int64) error {
	var sourceID string
	var err error
	if bootID != "" && startTicks > 0 {
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM core_epochs
			WHERE node_id = ? AND pid = ? AND boot_id = ? AND process_start_ticks = ?
			ORDER BY closed_at_ms DESC LIMIT 1`, nodeID, pid, bootID, startTicks).Scan(&sourceID)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM core_epochs
			WHERE node_id = ? AND pid = ? AND process_started_ms = ?
			ORDER BY closed_at_ms DESC LIMIT 1`, nodeID, pid, processStartedMs).Scan(&sourceID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.copyCursors", "find previous epoch: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO traffic_cursors
			(node_id, core_epoch_id, runtime_key, direction, last_counter_bytes,
			 baseline_kind, observed_at_ms)
		SELECT ?, ?, runtime_key, direction, last_counter_bytes, 'CONTINUOUS', `+dbNow+`
		FROM traffic_cursors WHERE core_epoch_id = ?`,
		target.NodeID, target.ID, sourceID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.copyCursors", "copy cursors: %v", err)
	}
	return nil
}

// recordGapTx inserts one gap.
func (r *Repository) recordGapTx(ctx context.Context, tx *sql.Tx, nodeID, epochID, reason string, runtimeKey *string, startedAtMs int64, lastKnownCounter *int64, details string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO traffic_gaps
			(id, node_id, core_epoch_id, runtime_key, reason, started_at_ms,
			 last_known_counter, details_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, `+dbNow+`)`,
		ulid.Make().String(), nodeID, epochID, runtimeKey, reason, startedAtMs,
		lastKnownCounter, details); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.recordGap", "insert gap: %v", err)
	}
	return nil
}

// --- cursor and ledger application ---

// credentialForRuntimeKeyTx resolves the user and credential of a runtime key
// belonging to the reporting node. Runtime keys from another node must never
// be attributed to this node's ledger.
func (r *Repository) credentialForRuntimeKeyTx(ctx context.Context, tx *sql.Tx, nodeID, runtimeKey string) (userID, credentialID string, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT c.user_id, c.id
		FROM user_credentials c
		JOIN inbounds i ON i.id = c.inbound_id
		WHERE c.runtime_key = ? AND i.node_id = ?`, runtimeKey, nodeID).Scan(&userID, &credentialID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", core.NewErrorf(core.ErrUnavailable, "traffic.Repository.credentialForRuntimeKey", "read credential: %v", err)
	}
	return userID, credentialID, nil
}

// findCursorTx returns the cursor of a key and direction in an epoch.
func (r *Repository) findCursorTx(ctx context.Context, tx *sql.Tx, nodeID, epochID, runtimeKey string, direction core.Direction) (*cursorRow, error) {
	var cursor cursorRow
	err := tx.QueryRowContext(ctx, `
		SELECT last_counter_bytes, baseline_kind FROM traffic_cursors
		WHERE node_id = ? AND core_epoch_id = ? AND runtime_key = ? AND direction = ?`,
		nodeID, epochID, runtimeKey, string(direction)).Scan(&cursor.last, &cursor.kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.findCursor", "read cursor: %v", err)
	}
	return &cursor, nil
}

type cursorRow struct {
	last int64
	kind BaselineKind
}

// upsertCursorTx writes the cursor at the observed value.
func (r *Repository) upsertCursorTx(ctx context.Context, tx *sql.Tx, nodeID, epochID, runtimeKey string, direction core.Direction, last int64, kind BaselineKind) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO traffic_cursors
			(node_id, core_epoch_id, runtime_key, direction, last_counter_bytes,
			 baseline_kind, observed_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, `+dbNow+`)
		ON CONFLICT(node_id, core_epoch_id, runtime_key, direction)
		DO UPDATE SET last_counter_bytes = excluded.last_counter_bytes,
		              observed_at_ms = excluded.observed_at_ms`,
		nodeID, epochID, runtimeKey, string(direction), last, string(kind)); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.upsertCursor", "upsert cursor: %v", err)
	}
	return nil
}

// insertLedgerTx inserts one immutable ledger entry. The idempotency key
// hashes the whole window including the runtime key: two users that happen
// to share a counter window are distinct entries, while a replayed window
// for the same user is silently skipped.
func (r *Repository) insertLedgerTx(ctx context.Context, tx *sql.Tx, nodeID, userID, credentialID, epochID, runtimeKey string, direction core.Direction, delta, before, after, observedAtMs int64) (bool, error) {
	key := ledgerIdempotencyKey(nodeID, epochID, runtimeKey, string(direction), before, after)
	observed := any(observedAtMs)
	if observedAtMs <= 0 {
		observed = time.Now().UnixMilli()
	}
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO usage_ledger
			(id, node_id, user_id, credential_id, core_epoch_id, direction,
			 delta_bytes, counter_before, counter_after, observed_at_ms,
			 idempotency_key, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'XRAY_STATS')`,
		ulid.Make().String(), nodeID, userID, credentialID, epochID, string(direction),
		delta, before, after, observed, key)
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertLedger", "insert ledger entry: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertLedger", "count ledger entry: %v", err)
	}
	return affected == 1, nil
}

// ledgerIdempotencyKey hashes the whole window and the counter identity.
// The runtime key is part of the key: without it, two users with the same
// counter window in the same epoch and direction would collide and one of
// them would be silently dropped.
func ledgerIdempotencyKey(nodeID, epochID, runtimeKey, direction string, before, after int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%d|%d", nodeID, epochID, runtimeKey, direction, before, after)))
	return hex.EncodeToString(sum[:])
}

// sampleItem is one counter of a sample with its resolved identity.
type sampleItem struct {
	counter      core.UserCounter
	userID       string
	credentialID string
	after        int64
	cursor       *cursorRow
}

// ApplySample applies one counter snapshot to the ledger in a single
// IMMEDIATE transaction: every cursor, ledger entry, gap and the
// last_sampled_at_ms timestamp commit together or not at all.
//
// A counter that went backwards proves that its counter restarted, but not
// when or from which origin. The sample therefore closes the old epoch
// INCOMPLETE/COUNTER_RESET, records the gap, opens a replacement epoch,
// carries the untouched cursors into it (so no other key is recounted from
// zero), and baselines the reset key at its current value with a zero
// delta: the unprovable first value never enters the ledger. Subsequent
// samples count normally from that baseline.
func (r *Repository) ApplySample(ctx context.Context, nodeID string, epoch *Epoch, counters []core.UserCounter) (ApplyResult, error) {
	return r.applySampleAt(ctx, nodeID, epoch, counters, 0)
}

// ApplySampleAt applies a remote Agent sample using its validated sampling
// timestamp, so offline uploads remain in their original reporting bucket.
func (r *Repository) ApplySampleAt(ctx context.Context, nodeID string, epoch *Epoch, counters []core.UserCounter, observedAtMs int64) (ApplyResult, error) {
	if observedAtMs <= 0 {
		return ApplyResult{}, core.NewError(core.ErrInvalidArgument, "traffic.Repository.ApplySampleAt", "observed time is required")
	}
	return r.applySampleAt(ctx, nodeID, epoch, counters, observedAtMs)
}

func (r *Repository) applySampleAt(ctx context.Context, nodeID string, epoch *Epoch, counters []core.UserCounter, observedAtMs int64) (ApplyResult, error) {
	var result ApplyResult
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		// Re-read the epoch inside the transaction: a concurrent sample
		// may have closed it (counter reset) since Observe returned.
		current, err := r.findOpenEpochTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if current == nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.ApplySample", "no open epoch for node %q", nodeID)
		}
		if current.ID != epoch.ID {
			// The epoch this sample was read under is gone. Applying the
			// counters to the new epoch would attribute another process'
			// traffic to it, so the sample is discarded and the window is
			// recorded as a gap.
			since := epoch.OpenedAtMs
			if epoch.LastSampledAtMs != nil {
				since = *epoch.LastSampledAtMs
			}
			if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonCollectorPaused,
				nil, since, nil, `{"note":"sample arrived after its epoch was closed"}`); err != nil {
				return err
			}
			result.Gaps = append(result.Gaps, Gap{
				NodeID: nodeID, EpochID: epoch.ID, Reason: gapReasonCollectorPaused, StartedAtMs: since,
			})
			return errStaleSample
		}

		// Phase 1: resolve every counter and detect rollbacks before any
		// epoch transition, so one sample cannot open a chain of epochs.
		var items []sampleItem
		rollbackKeys := map[string]bool{}
		for _, counter := range counters {
			if counter.RuntimeKey == "" {
				continue
			}
			userID, credentialID, err := r.credentialForRuntimeKeyTx(ctx, tx, nodeID, counter.RuntimeKey)
			if err != nil {
				return err
			}
			if credentialID == "" {
				// A counter NetDock cannot attribute: record the gap,
				// never fabricate ledger rows.
				if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonUnknownTakeover,
					&counter.RuntimeKey, epoch.OpenedAtMs, int64Ptr(int64(counter.Bytes)),
					`{"note":"counter without a desired credential record"}`); err != nil {
					return err
				}
				result.Gaps = append(result.Gaps, Gap{
					NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &counter.RuntimeKey,
					Reason: gapReasonUnknownTakeover, StartedAtMs: epoch.OpenedAtMs,
				})
				continue
			}
			cursor, err := r.findCursorTx(ctx, tx, nodeID, epoch.ID, counter.RuntimeKey, counter.Direction)
			if err != nil {
				return err
			}
			after := int64(counter.Bytes)
			if cursor != nil && after < cursor.last {
				rollbackKeys[counter.RuntimeKey] = true
			}
			items = append(items, sampleItem{
				counter: counter, userID: userID, credentialID: credentialID,
				after: after, cursor: cursor,
			})
		}

		// Phase 2: rollback handling. The old epoch closes exactly once,
		// one gap is recorded per reset key, the untouched cursors move to
		// the replacement epoch, and the reset keys keep no cursor so their
		// first value is baselined conservatively below.
		if len(rollbackKeys) > 0 {
			if err := r.closeEpochTx(ctx, tx, epoch, epochIntegrityIncomplete, anomalyCounterReset); err != nil {
				return err
			}
			since := epoch.OpenedAtMs
			if epoch.IncompleteSinceMs != nil {
				since = *epoch.IncompleteSinceMs
			}
			for key := range rollbackKeys {
				for _, item := range items {
					if item.counter.RuntimeKey != key || item.cursor == nil || item.after >= item.cursor.last {
						continue
					}
					last := item.cursor.last
					if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonCounterReset,
						&item.counter.RuntimeKey, since, &last,
						`{"note":"counter went backwards; the first value after the reset has no provable window"}`); err != nil {
						return err
					}
					result.Gaps = append(result.Gaps, Gap{
						NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &item.counter.RuntimeKey,
						Reason: gapReasonCounterReset, StartedAtMs: since, LastKnownCounter: &last,
					})
					break
				}
			}
			replacement, err := r.insertEpochTx(ctx, tx, nodeID, epochReasonCounterReset, nil, nil, nil, nil, nil)
			if err != nil {
				return err
			}
			result.NewEpoch = replacement
			for _, item := range items {
				if item.cursor == nil || rollbackKeys[item.counter.RuntimeKey] {
					continue
				}
				if err := r.upsertCursorTx(ctx, tx, nodeID, replacement.ID, item.counter.RuntimeKey,
					item.counter.Direction, item.cursor.last, BaselineContinuous); err != nil {
					return err
				}
			}
			epoch = replacement
		}

		// Phase 3: apply every counter against the (possibly replaced)
		// epoch. Only identity-proven new processes count from zero.
		for _, item := range items {
			key := item.counter.RuntimeKey
			cursor, err := r.findCursorTx(ctx, tx, nodeID, epoch.ID, key, item.counter.Direction)
			if err != nil {
				return err
			}
			after := item.after
			switch {
			case cursor == nil && identityProvenNewEpoch(epoch):
				// A new process is proven by the observed identity change:
				// its counters start at zero and the whole value is new.
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, key, item.counter.Direction, after, BaselineKnownZeroNewEpoch); err != nil {
					return err
				}
				inserted, err := r.insertLedgerTx(ctx, tx, nodeID, item.userID, item.credentialID, epoch.ID, key, item.counter.Direction, after, 0, after, observedAtMs)
				if err != nil {
					return err
				}
				if inserted {
					result.LedgerEntries = append(result.LedgerEntries, LedgerEntry{
						NodeID: nodeID, UserID: item.userID, CredentialID: item.credentialID, EpochID: epoch.ID,
						Direction: item.counter.Direction, DeltaBytes: after, CounterBefore: 0, CounterAfter: after,
					})
				}

			case cursor == nil:
				// No trustworthy zero origin: baseline at the current value
				// and record the gap. A reset key already has its gap from
				// phase 2, so it is not duplicated.
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, key, item.counter.Direction, after, BaselineUnknownTakeover); err != nil {
					return err
				}
				if !rollbackKeys[key] {
					if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonUnknownTakeover,
						&item.counter.RuntimeKey, epoch.OpenedAtMs, int64Ptr(after),
						`{"note":"takeover baseline; the traffic before the first observation is not counted"}`); err != nil {
						return err
					}
					result.Gaps = append(result.Gaps, Gap{
						NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &item.counter.RuntimeKey,
						Reason: gapReasonUnknownTakeover, StartedAtMs: epoch.OpenedAtMs, LastKnownCounter: int64Ptr(after),
					})
				}

			case after < cursor.last:
				// A rollback on a key that was not part of the sample's
				// reset detection (for example a carried cursor): baseline
				// conservatively instead of trusting an unproven origin.
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, key, item.counter.Direction, after, BaselineUnknownTakeover); err != nil {
					return err
				}
				last := cursor.last
				if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonCounterReset,
					&item.counter.RuntimeKey, epoch.OpenedAtMs, &last,
					`{"note":"counter went backwards without a provable origin"}`); err != nil {
					return err
				}
				result.Gaps = append(result.Gaps, Gap{
					NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &item.counter.RuntimeKey,
					Reason: gapReasonCounterReset, StartedAtMs: epoch.OpenedAtMs, LastKnownCounter: &last,
				})

			default:
				// Continuous: delta against the persisted cursor.
				delta := after - cursor.last
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, key, item.counter.Direction, after, cursor.kind); err != nil {
					return err
				}
				if delta > 0 {
					inserted, err := r.insertLedgerTx(ctx, tx, nodeID, item.userID, item.credentialID, epoch.ID, key, item.counter.Direction, delta, cursor.last, after, observedAtMs)
					if err != nil {
						return err
					}
					if inserted {
						result.LedgerEntries = append(result.LedgerEntries, LedgerEntry{
							NodeID: nodeID, UserID: item.userID, CredentialID: item.credentialID, EpochID: epoch.ID,
							Direction: item.counter.Direction, DeltaBytes: delta, CounterBefore: cursor.last, CounterAfter: after,
						})
					}
				}
			}
		}

		if r.testHookBeforeSampleCommit != nil {
			if err := r.testHookBeforeSampleCommit(); err != nil {
				return err
			}
		}
		lastSampled := observedAtMs
		if lastSampled <= 0 {
			lastSampled = time.Now().UnixMilli()
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE core_epochs SET last_sampled_at_ms = ? WHERE id = ?`, lastSampled, epoch.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.ApplySample", "update last sample: %v", err)
		}
		return nil
	})
	if errors.Is(err, errStaleSample) {
		// The gap was committed with the transaction; report the discard.
		return result, ErrStaleSample
	}
	if err != nil {
		return ApplyResult{}, err
	}
	return result, nil
}

// errStaleSample is the internal marker used to commit the gap and skip the
// sample; callers see ErrStaleSample.
var errStaleSample = errors.New("traffic: stale sample")

// identityProvenNewEpoch reports whether the epoch was opened because a
// full process identity was observed to be new. Only then may counters
// start from zero without further evidence.
func identityProvenNewEpoch(epoch *Epoch) bool {
	return epoch.Reason == epochReasonStart || epoch.Reason == epochReasonRestart
}

// RecordGap records a gap outside a sample transaction (for sampling
// failures and probe failures).
func (r *Repository) RecordGap(ctx context.Context, nodeID, epochID, reason string, runtimeKey *string, startedAtMs int64, lastKnownCounter *int64, details string) error {
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		return r.recordGapTx(ctx, tx, nodeID, epochID, reason, runtimeKey, startedAtMs, lastKnownCounter, details)
	})
}

// SeedKnownZeroUser writes the zero cursors of a brand-new user into the
// current open epoch, before the runtime AddUser. It opens a placeholder
// epoch when none exists yet. The call is idempotent.
func (r *Repository) SeedKnownZeroUser(ctx context.Context, nodeID, runtimeKey string) error {
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		epoch, err := r.findOpenEpochTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if epoch == nil {
			epoch, err = r.insertEpochTx(ctx, tx, nodeID, epochReasonUnknown, nil, nil, nil, nil, nil)
			if err != nil {
				return err
			}
		}
		for _, direction := range []core.Direction{core.DirectionUplink, core.DirectionDownlink} {
			if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, runtimeKey, direction, 0, BaselineKnownZeroNewUser); err != nil {
				return err
			}
		}
		return nil
	})
}

func int64Ptr(value int64) *int64 { return &value }

var _ = time.Now
