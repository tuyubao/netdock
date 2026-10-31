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
		SELECT id, node_id, pid, process_started_ms, xray_uptime_seconds, reason,
		       integrity_status, anomaly_reason, opened_at_ms, last_sampled_at_ms,
		       incomplete_since_ms, closed_at_ms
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
		processStarted  sql.NullInt64
		uptime          sql.NullInt64
		anomaly         sql.NullString
		lastSampled     sql.NullInt64
		incompleteSince sql.NullInt64
		closedAt        sql.NullInt64
	)
	err := row.Scan(
		&epoch.ID, &epoch.NodeID, &pid, &processStarted, &uptime, &epoch.Reason,
		&epoch.Integrity, &anomaly, &epoch.OpenedAtMs, &lastSampled,
		&incompleteSince, &closedAt)
	if err != nil {
		return err
	}
	if pid.Valid {
		value := int(pid.Int64)
		epoch.PID = &value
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
func (r *Repository) insertEpochTx(ctx context.Context, tx *sql.Tx, nodeID, reason string, pid *int, processStartedMs *int64, uptime *uint32) (*Epoch, error) {
	epoch := &Epoch{
		ID:        ulid.Make().String(),
		NodeID:    nodeID,
		Reason:    reason,
		Integrity: epochIntegrityOpen,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO core_epochs
			(id, node_id, pid, process_started_ms, xray_uptime_seconds, reason,
			 integrity_status, opened_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, 'OPEN', `+dbNow+`)`,
		epoch.ID, nodeID, pid, processStartedMs, uptime, reason); err != nil {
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

// fillEpochIdentityTx records the first observed identity of an epoch.
func (r *Repository) fillEpochIdentityTx(ctx context.Context, tx *sql.Tx, epoch *Epoch, pid int, processStartedMs int64, uptime uint32) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE core_epochs SET pid = ?, process_started_ms = ?, xray_uptime_seconds = ?
		WHERE id = ?`, pid, processStartedMs, uptime, epoch.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.fillEpochIdentity", "fill epoch identity: %v", err)
	}
	epoch.PID = &pid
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

// copyCursorsFromSameIdentityTx carries the cursors of the most recent
// closed epoch of the same process into a new epoch: the counters kept
// counting while NetDock was down, so the delta chain continues without
// loss and without duplication.
func (r *Repository) copyCursorsFromSameIdentityTx(ctx context.Context, tx *sql.Tx, nodeID string, target *Epoch, pid int, processStartedMs int64) error {
	var sourceID string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM core_epochs
		WHERE node_id = ? AND pid = ? AND process_started_ms = ?
		ORDER BY closed_at_ms DESC LIMIT 1`, nodeID, pid, processStartedMs).Scan(&sourceID)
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

// credentialForRuntimeKeyTx resolves the user and credential of a runtime
// key.
func (r *Repository) credentialForRuntimeKeyTx(ctx context.Context, tx *sql.Tx, runtimeKey string) (userID, credentialID string, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT user_id, id FROM user_credentials WHERE runtime_key = ?`, runtimeKey).Scan(&userID, &credentialID)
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

// insertLedgerTx inserts one immutable ledger entry. The idempotency key is
// the hash of the whole window: a replayed window conflicts and is
// silently skipped.
func (r *Repository) insertLedgerTx(ctx context.Context, tx *sql.Tx, nodeID, userID, credentialID, epochID string, direction core.Direction, delta, before, after int64) (bool, error) {
	key := ledgerIdempotencyKey(nodeID, epochID, string(direction), before, after)
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO usage_ledger
			(id, node_id, user_id, credential_id, core_epoch_id, direction,
			 delta_bytes, counter_before, counter_after, observed_at_ms,
			 idempotency_key, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, `+dbNow+`, ?, 'XRAY_STATS')`,
		ulid.Make().String(), nodeID, userID, credentialID, epochID, string(direction),
		delta, before, after, key)
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertLedger", "insert ledger entry: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "traffic.Repository.insertLedger", "count ledger entry: %v", err)
	}
	return affected == 1, nil
}

// ledgerIdempotencyKey hashes the whole window.
func ledgerIdempotencyKey(nodeID, epochID, direction string, before, after int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d", nodeID, epochID, direction, before, after)))
	return hex.EncodeToString(sum[:])
}

// ApplySample applies one counter snapshot to the ledger in a single
// IMMEDIATE transaction: every cursor, ledger entry, gap and the
// last_sampled_at_ms timestamp commit together or not at all.
//
// A counter that went backwards is a reset: the old epoch closes
// INCOMPLETE/COUNTER_RESET with a gap, a new epoch opens, and the current
// value counts from zero in it.
func (r *Repository) ApplySample(ctx context.Context, nodeID string, epoch *Epoch, counters []core.UserCounter) (ApplyResult, error) {
	var result ApplyResult
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		// Re-read the epoch inside the transaction: a concurrent sample
		// may have closed it (counter reset) since Observe returned.
		current, err := r.findOpenEpochTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if current == nil || current.ID != epoch.ID {
			// The epoch was closed concurrently; retry with the current
			// one instead of writing into a closed epoch.
			epoch = current
		}
		if epoch == nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.ApplySample", "no open epoch for node %q", nodeID)
		}

		for _, counter := range counters {
			if counter.RuntimeKey == "" {
				continue
			}
			userID, credentialID, err := r.credentialForRuntimeKeyTx(ctx, tx, counter.RuntimeKey)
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

			switch {
			case cursor == nil && (epoch.Reason == epochReasonStart || epoch.Reason == epochReasonRestart || epoch.Reason == epochReasonCounterReset):
				// A fresh process counts from zero for every user.
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, counter.RuntimeKey, counter.Direction, after, BaselineKnownZeroNewEpoch); err != nil {
					return err
				}
				inserted, err := r.insertLedgerTx(ctx, tx, nodeID, userID, credentialID, epoch.ID, counter.Direction, after, 0, after)
				if err != nil {
					return err
				}
				if inserted {
					result.LedgerEntries = append(result.LedgerEntries, LedgerEntry{
						NodeID: nodeID, UserID: userID, CredentialID: credentialID, EpochID: epoch.ID,
						Direction: counter.Direction, DeltaBytes: after, CounterBefore: 0, CounterAfter: after,
					})
				}

			case cursor == nil:
				// Unknown history: baseline at the current value, record
				// the gap, count nothing.
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, counter.RuntimeKey, counter.Direction, after, BaselineUnknownTakeover); err != nil {
					return err
				}
				if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonUnknownTakeover,
					&counter.RuntimeKey, epoch.OpenedAtMs, int64Ptr(after),
					`{"note":"takeover baseline; traffic before the first observation is not counted"}`); err != nil {
					return err
				}
				result.Gaps = append(result.Gaps, Gap{
					NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &counter.RuntimeKey,
					Reason: gapReasonUnknownTakeover, StartedAtMs: epoch.OpenedAtMs, LastKnownCounter: int64Ptr(after),
				})

			case after < cursor.last:
				// Counter rollback: the process restarted without an
				// observed identity change. Close the old epoch, open a
				// COUNTER_RESET one and count the current value from zero.
				if err := r.closeEpochTx(ctx, tx, epoch, epochIntegrityIncomplete, anomalyCounterReset); err != nil {
					return err
				}
				since := epoch.OpenedAtMs
				if epoch.IncompleteSinceMs != nil {
					since = *epoch.IncompleteSinceMs
				}
				if err := r.recordGapTx(ctx, tx, nodeID, epoch.ID, gapReasonCounterReset,
					&counter.RuntimeKey, since, int64Ptr(cursor.last),
					`{"note":"counter went backwards; the new process value counts from zero"}`); err != nil {
					return err
				}
				result.Gaps = append(result.Gaps, Gap{
					NodeID: nodeID, EpochID: epoch.ID, RuntimeKey: &counter.RuntimeKey,
					Reason: gapReasonCounterReset, StartedAtMs: since, LastKnownCounter: int64Ptr(cursor.last),
				})
				// The counter rollback disproves the recorded identity: the
				// replacement epoch opens without one (NULLs are distinct
				// under the node/pid/start-time uniqueness constraint).
				replacement, err := r.insertEpochTx(ctx, tx, nodeID, epochReasonCounterReset, nil, nil, nil)
				if err != nil {
					return err
				}
				result.NewEpoch = replacement
				epoch = replacement
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, counter.RuntimeKey, counter.Direction, after, BaselineKnownZeroNewEpoch); err != nil {
					return err
				}
				inserted, err := r.insertLedgerTx(ctx, tx, nodeID, userID, credentialID, epoch.ID, counter.Direction, after, 0, after)
				if err != nil {
					return err
				}
				if inserted {
					result.LedgerEntries = append(result.LedgerEntries, LedgerEntry{
						NodeID: nodeID, UserID: userID, CredentialID: credentialID, EpochID: epoch.ID,
						Direction: counter.Direction, DeltaBytes: after, CounterBefore: 0, CounterAfter: after,
					})
				}

			default:
				// Continuous: delta against the persisted cursor.
				delta := after - cursor.last
				if err := r.upsertCursorTx(ctx, tx, nodeID, epoch.ID, counter.RuntimeKey, counter.Direction, after, cursor.kind); err != nil {
					return err
				}
				if delta > 0 {
					inserted, err := r.insertLedgerTx(ctx, tx, nodeID, userID, credentialID, epoch.ID, counter.Direction, delta, cursor.last, after)
					if err != nil {
						return err
					}
					if inserted {
						result.LedgerEntries = append(result.LedgerEntries, LedgerEntry{
							NodeID: nodeID, UserID: userID, CredentialID: credentialID, EpochID: epoch.ID,
							Direction: counter.Direction, DeltaBytes: delta, CounterBefore: cursor.last, CounterAfter: after,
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
		_, err = tx.ExecContext(ctx, `
			UPDATE core_epochs SET last_sampled_at_ms = `+dbNow+` WHERE id = ?`, epoch.ID)
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, "traffic.Repository.ApplySample", "update last sample: %v", err)
		}
		return nil
	})
	if err != nil {
		return ApplyResult{}, err
	}
	return result, nil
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
			epoch, err = r.insertEpochTx(ctx, tx, nodeID, epochReasonUnknown, nil, nil, nil)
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
