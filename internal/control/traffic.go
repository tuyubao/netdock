package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/traffic"
)

// Traffic error classes.
var (
	ErrStaleTrafficBatch = errors.New("control: traffic batch is stale or out of order")
	ErrTrafficDigest     = errors.New("control: traffic batch digest mismatch")
	ErrTrafficBatchSize  = errors.New("control: traffic batch is invalid or too large")
)

// TrafficIngest applies Agent batches to the central append-only ledger.
type TrafficIngest struct {
	db     *sql.DB
	repo   *traffic.Repository
	epochs *traffic.EpochManager
	now    func() time.Time
}

// CleanupAppliedBefore removes old, already acknowledged batch payloads in a
// bounded transaction. agent_state retains the last accepted sequence, so a
// replay remains idempotent after these diagnostic payloads expire.
func (t *TrafficIngest) CleanupAppliedBefore(ctx context.Context, beforeMs int64, limit int) (int64, error) {
	if limit <= 0 || limit > 10000 {
		limit = 10000
	}
	result, err := t.db.ExecContext(ctx, `
		DELETE FROM agent_traffic_batches
		WHERE rowid IN (
			SELECT rowid FROM agent_traffic_batches
			WHERE state = 'APPLIED' AND applied_at_ms IS NOT NULL AND applied_at_ms < ?
			ORDER BY applied_at_ms
			LIMIT ?
		)`, beforeMs, limit)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "control.TrafficIngest.CleanupAppliedBefore", "cleanup traffic batches: %v", err)
	}
	return result.RowsAffected()
}

// NewTrafficIngest returns a traffic ingest service.
func NewTrafficIngest(db *sql.DB, repo *traffic.Repository, epochs *traffic.EpochManager, now func() time.Time) (*TrafficIngest, error) {
	if db == nil || repo == nil || epochs == nil {
		return nil, errors.New("control: traffic ingest requires database, repository and epoch manager")
	}
	if now == nil {
		now = time.Now
	}
	return &TrafficIngest{db: db, repo: repo, epochs: epochs, now: now}, nil
}

// Ingest validates and applies up to 100 ordered batches. Repeated batches are
// acknowledged without applying counters twice.
func (t *TrafficIngest) Ingest(ctx context.Context, nodeID string, batches []agentproto.TrafficBatch) (*agentproto.TrafficUploadResponse, error) {
	if len(batches) == 0 || len(batches) > agentproto.MaxTrafficBatches {
		return nil, ErrTrafficBatchSize
	}
	for _, batch := range batches {
		if batch.NodeID != nodeID || batch.AgentEpochID == "" || batch.Sequence <= 0 ||
			batch.SampledAtMs <= 0 || batch.SampledAtMs > t.now().Add(5*time.Minute).UnixMilli() || len(batch.Counters) > 20000 {
			return nil, ErrTrafficBatchSize
		}
		for _, counter := range batch.Counters {
			if strings.TrimSpace(counter.RuntimeKey) == "" || counter.Uplink < 0 || counter.Downlink < 0 {
				return nil, ErrTrafficBatchSize
			}
		}
		if agentproto.TrafficBatchDigest(batch) != batch.SHA256 {
			return nil, ErrTrafficDigest
		}
		payload, err := json.Marshal(batch)
		if err != nil || len(payload) > agentproto.MaxTrafficBatchBytes {
			return nil, ErrTrafficBatchSize
		}
		alreadyApplied, err := t.recordBatch(ctx, nodeID, batch, payload)
		if err != nil {
			return nil, err
		}
		if alreadyApplied {
			continue
		}
		if err := t.applyBatch(ctx, nodeID, batch); err != nil {
			if errors.Is(err, ErrStaleTrafficBatch) {
				if discardErr := t.discardPendingBatch(ctx, nodeID, batch); discardErr != nil {
					return nil, discardErr
				}
			}
			return nil, err
		}
	}
	acks := make([]agentproto.TrafficAck, 0, len(batches))
	for _, batch := range batches {
		acks = append(acks, agentproto.TrafficAck{AgentEpochID: batch.AgentEpochID, Sequence: batch.Sequence})
	}
	return &agentproto.TrafficUploadResponse{Acks: acks}, nil
}

func (t *TrafficIngest) discardPendingBatch(ctx context.Context, nodeID string, batch agentproto.TrafficBatch) error {
	_, err := t.db.ExecContext(ctx, `DELETE FROM agent_traffic_batches
		WHERE node_id=? AND agent_epoch_id=? AND sequence=? AND state='PENDING'`,
		nodeID, batch.AgentEpochID, batch.Sequence)
	return err
}

func (t *TrafficIngest) recordBatch(ctx context.Context, nodeID string, batch agentproto.TrafficBatch, payload []byte) (bool, error) {
	const op = "control.TrafficIngest.recordBatch"
	applied := false
	err := database.WithImmediateTx(ctx, t.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_traffic_batches
				(node_id, agent_epoch_id, sequence, sampled_at_ms, payload_sha256,
				 payload_json, state, received_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, 'PENDING', ?)`,
			nodeID, batch.AgentEpochID, batch.Sequence, batch.SampledAtMs,
			batch.SHA256, string(payload), t.now().UnixMilli())
		if err != nil {
			return err
		}
		inserted, _ := result.RowsAffected()
		var state string
		var storedSHA string
		if err := tx.QueryRowContext(ctx, `
			SELECT state, payload_sha256 FROM agent_traffic_batches
			WHERE node_id = ? AND agent_epoch_id = ? AND sequence = ?`,
			nodeID, batch.AgentEpochID, batch.Sequence).Scan(&state, &storedSHA); err != nil {
			return err
		}
		if storedSHA != batch.SHA256 {
			return ErrTrafficDigest
		}
		if inserted == 0 && state == "APPLIED" {
			applied = true
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrTrafficDigest) {
			return false, ErrTrafficDigest
		}
		return false, core.NewErrorf(core.ErrUnavailable, op, "record traffic batch: %v", err)
	}
	return applied, nil
}

type trafficStateRow struct {
	lastEpoch   string
	lastSeq     int64
	expectedSeq int64
	lastSampled int64
}

func (t *TrafficIngest) loadState(ctx context.Context, nodeID string) (*trafficStateRow, error) {
	state := &trafficStateRow{}
	var epoch sql.NullString
	var sampled sql.NullInt64
	err := t.db.QueryRowContext(ctx, `
		SELECT last_agent_epoch_id, last_sequence, expected_sequence, last_sampled_at_ms
		FROM agent_state WHERE node_id = ?`, nodeID).Scan(
		&epoch, &state.lastSeq, &state.expectedSeq, &sampled)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	state.lastEpoch = epoch.String
	state.lastSampled = sampled.Int64
	return state, nil
}

func (t *TrafficIngest) applyBatch(ctx context.Context, nodeID string, batch agentproto.TrafficBatch) error {
	const op = "control.TrafficIngest.applyBatch"
	state, err := t.loadState(ctx, nodeID)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read traffic state: %v", err)
	}
	if state.lastEpoch != "" {
		if batch.SampledAtMs < state.lastSampled {
			return ErrStaleTrafficBatch
		}
		if batch.AgentEpochID == state.lastEpoch {
			if batch.Sequence <= state.lastSeq {
				// A batch that is not in the idempotency table but is older
				// than the acknowledged sequence was lost; acknowledge it
				// without fabricating counters.
				return t.markApplied(ctx, nodeID, batch)
			}
		} else if batch.SampledAtMs < state.lastSampled {
			return ErrStaleTrafficBatch
		}
	}
	expected := state.expectedSeq
	if expected <= 0 {
		expected = 1
	}
	if (state.lastEpoch == "" || batch.AgentEpochID == state.lastEpoch) && batch.Sequence > expected {
		started := state.lastSampled
		if started <= 0 {
			started = batch.SampledAtMs
		}
		if err := t.SequenceGap(ctx, nodeID, batch, started); err != nil {
			return err
		}
	} else if state.lastEpoch != "" && batch.AgentEpochID != state.lastEpoch && batch.Sequence > 1 {
		if err := t.SequenceGap(ctx, nodeID, batch, batch.SampledAtMs); err != nil {
			return err
		}
	}
	identity := core.CoreProcessIdentity{
		PID:           batch.Identity.PID,
		BootID:        batch.Identity.BootID,
		StartTicks:    batch.Identity.StartTicks,
		StartedAt:     time.UnixMilli(batch.Identity.ProcessStartedMs),
		UptimeSeconds: batch.Identity.UptimeSeconds,
	}
	epoch, err := t.epochs.Observe(ctx, nodeID, identity, false, false)
	if err != nil {
		return err
	}
	if batch.Gap != nil && batch.Gap.Reason != "" {
		started := batch.Gap.StartedAtMs
		if started <= 0 {
			started = batch.SampledAtMs
		}
		var runtimeKey *string
		if strings.TrimSpace(batch.Gap.RuntimeKey) != "" {
			runtimeKey = &batch.Gap.RuntimeKey
		}
		if err := t.repo.RecordGap(ctx, nodeID, epoch.ID, batch.Gap.Reason, runtimeKey, started,
			nil, `{"source":"agent"}`); err != nil {
			return err
		}
	}
	if len(batch.Counters) > 0 {
		counters := make([]core.UserCounter, 0, len(batch.Counters))
		for _, counter := range batch.Counters {
			if counter.Uplink < 0 || counter.Downlink < 0 {
				return ErrTrafficBatchSize
			}
			counters = append(counters,
				core.UserCounter{RuntimeKey: counter.RuntimeKey, Direction: core.DirectionUplink, Bytes: uint64(counter.Uplink)},
				core.UserCounter{RuntimeKey: counter.RuntimeKey, Direction: core.DirectionDownlink, Bytes: uint64(counter.Downlink)})
		}
		if _, err := t.repo.ApplySampleAt(ctx, nodeID, epoch, counters, batch.SampledAtMs); err != nil {
			return err
		}
	}
	return t.markApplied(ctx, nodeID, batch)
}

func (t *TrafficIngest) markApplied(ctx context.Context, nodeID string, batch agentproto.TrafficBatch) error {
	const op = "control.TrafficIngest.markApplied"
	now := t.now().UnixMilli()
	return database.WithImmediateTx(ctx, t.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_traffic_batches SET state = 'APPLIED', applied_at_ms = ?, payload_json = '{}'
			WHERE node_id = ? AND agent_epoch_id = ? AND sequence = ? AND state = 'PENDING'`,
			now, nodeID, batch.AgentEpochID, batch.Sequence); err != nil {
			return err
		}
		state, err := t.loadStateTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		lastEpoch := state.lastEpoch
		lastSeq := state.lastSeq
		expected := state.expectedSeq
		if lastEpoch != batch.AgentEpochID {
			lastEpoch = batch.AgentEpochID
			lastSeq = batch.Sequence
			expected = batch.Sequence + 1
		} else {
			if batch.Sequence > lastSeq {
				lastSeq = batch.Sequence
			}
			expected = lastSeq + 1
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO agent_state
				(node_id, last_agent_epoch_id, last_sequence, expected_sequence, last_sampled_at_ms)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(node_id) DO UPDATE SET last_agent_epoch_id = excluded.last_agent_epoch_id,
				last_sequence = excluded.last_sequence, expected_sequence = excluded.expected_sequence,
				last_sampled_at_ms = MAX(COALESCE(agent_state.last_sampled_at_ms,0), excluded.last_sampled_at_ms)`,
			nodeID, lastEpoch, lastSeq, expected, batch.SampledAtMs)
		return err
	})
}

func (t *TrafficIngest) loadStateTx(ctx context.Context, tx *sql.Tx, nodeID string) (*trafficStateRow, error) {
	state := &trafficStateRow{}
	var epoch sql.NullString
	var sampled sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT last_agent_epoch_id, last_sequence, expected_sequence, last_sampled_at_ms
		FROM agent_state WHERE node_id = ?`, nodeID).Scan(
		&epoch, &state.lastSeq, &state.expectedSeq, &sampled)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	state.lastEpoch = epoch.String
	state.lastSampled = sampled.Int64
	return state, nil
}

// SequenceGap records a gap for missing Agent sequences before applying the
// current batch.
func (t *TrafficIngest) SequenceGap(ctx context.Context, nodeID string, batch agentproto.TrafficBatch,
	startedAtMs int64) error {
	identity := core.CoreProcessIdentity{
		PID: batch.Identity.PID, BootID: batch.Identity.BootID,
		StartTicks: batch.Identity.StartTicks, StartedAt: time.UnixMilli(batch.Identity.ProcessStartedMs),
		UptimeSeconds: batch.Identity.UptimeSeconds,
	}
	epoch, err := t.epochs.Observe(ctx, nodeID, identity, false, false)
	if err != nil {
		return err
	}
	return t.repo.RecordGap(ctx, nodeID, epoch.ID, "AGENT_SEQUENCE_GAP", nil, startedAtMs,
		nil, `{"source":"agent","note":"one or more Agent traffic batches were not received"}`)
}
