package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"netdock/internal/agentproto"
)

// EnqueueTrafficBatch stores one pending batch. When the bounded cache is
// full, the oldest batch is dropped and an explicit CACHE_OVERFLOW gap marker
// takes its place; traffic is never silently discarded.
func (s *Store) EnqueueTrafficBatch(ctx context.Context, batch agentproto.TrafficBatch, maxBatches int) (bool, error) {
	if maxBatches <= 0 {
		maxBatches = 10000
	}
	payload, err := json.Marshal(batch)
	if err != nil {
		return false, err
	}
	var overflow bool
	err = func() error {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_traffic_batches`).Scan(&count); err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if count >= maxBatches {
			var oldestEpoch string
			var oldestSequence, oldestSampled int64
			err := s.db.QueryRowContext(ctx, `
				SELECT agent_epoch_id, sequence, sampled_at_ms FROM agent_traffic_batches
				ORDER BY created_at_ms ASC, sequence ASC LIMIT 1`).Scan(
				&oldestEpoch, &oldestSequence, &oldestSampled)
			if errors.Is(err, sql.ErrNoRows) {
				// Nothing to evict; fall through and insert.
			} else if err != nil {
				return err
			} else {
				if _, err := s.db.ExecContext(ctx, `
					DELETE FROM agent_traffic_batches WHERE agent_epoch_id = ? AND sequence = ?`,
					oldestEpoch, oldestSequence); err != nil {
					return err
				}
				marker := agentproto.TrafficBatch{
					NodeID: batch.NodeID, AgentEpochID: batch.AgentEpochID,
					Sequence: batch.Sequence, SampledAtMs: batch.SampledAtMs,
					Identity: batch.Identity,
					Gap: &agentproto.TrafficGapMarker{
						Reason: "AGENT_CACHE_OVERFLOW", StartedAtMs: oldestSampled,
						EndedAtMs: batch.SampledAtMs,
					},
				}
				marker.SHA256 = agentproto.TrafficBatchDigest(marker)
				encoded, err := json.Marshal(marker)
				if err != nil {
					return err
				}
				if _, err := s.db.ExecContext(ctx, `
					INSERT OR REPLACE INTO agent_traffic_batches
						(agent_epoch_id, sequence, sampled_at_ms, payload_sha256, payload_json, created_at_ms)
					VALUES (?, ?, ?, ?, ?, ?)`,
					marker.AgentEpochID, marker.Sequence, marker.SampledAtMs, marker.SHA256,
					string(encoded), now); err != nil {
					return err
				}
				overflow = true
				return nil
			}
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_traffic_batches
				(agent_epoch_id, sequence, sampled_at_ms, payload_sha256, payload_json, created_at_ms)
			VALUES (?, ?, ?, ?, ?, ?)`,
			batch.AgentEpochID, batch.Sequence, batch.SampledAtMs, batch.SHA256,
			string(payload), now); err != nil {
			return err
		}
		return nil
	}()
	return overflow, err
}

// PendingTrafficBatches returns the oldest pending batches in insertion order.
func (s *Store) PendingTrafficBatches(ctx context.Context, limit int) ([]agentproto.TrafficBatch, error) {
	if limit <= 0 || limit > agentproto.MaxTrafficBatches {
		limit = agentproto.MaxTrafficBatches
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT payload_json FROM agent_traffic_batches
		ORDER BY created_at_ms ASC, agent_epoch_id ASC, sequence ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agentproto.TrafficBatch{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var batch agentproto.TrafficBatch
		if err := json.Unmarshal([]byte(raw), &batch); err != nil {
			return nil, fmt.Errorf("agent: corrupt traffic batch: %w", err)
		}
		out = append(out, batch)
	}
	return out, rows.Err()
}

// MarkTrafficUploaded deletes acknowledged batches.
func (s *Store) MarkTrafficUploaded(ctx context.Context, acks []agentproto.TrafficAck) error {
	for _, ack := range acks {
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM agent_traffic_batches WHERE agent_epoch_id = ? AND sequence = ?`,
			ack.AgentEpochID, ack.Sequence); err != nil {
			return err
		}
	}
	return nil
}

// TrafficBacklog returns the number of pending batches.
func (s *Store) TrafficBacklog(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_traffic_batches`).Scan(&count)
	return count, err
}

// TrafficSequence returns the persisted epoch/sequence continuity.
func (s *Store) TrafficSequence(ctx context.Context) (string, int64, error) {
	epoch, err := kvString(s.db, ctx, "traffic_epoch_id")
	if err != nil {
		return "", 0, err
	}
	sequence, err := kvInt(s.db, ctx, "traffic_sequence")
	return epoch, sequence, err
}

// SetTrafficSequence persists the next epoch/sequence continuity.
func (s *Store) SetTrafficSequence(ctx context.Context, epoch string, sequence int64) error {
	return databaseImmediate(ctx, s.db, func(tx *sql.Tx) error {
		if err := setKV(tx, ctx, "traffic_epoch_id", epoch); err != nil {
			return err
		}
		return setKV(tx, ctx, "traffic_sequence", fmt.Sprint(sequence))
	})
}

func kvString(db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ctx context.Context, key string) (string, error) {
	var value string
	err := db.QueryRowContext(ctx, `SELECT value FROM agent_kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func databaseImmediate(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
