package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/traffic"
)

// TrafficSampler collects local cumulative counters into bounded batches.
type TrafficSampler struct {
	store    *Store
	counters core.TrafficCounterReader
	probe    traffic.ProcessIdentityProbe
	nodeID   string
	max      int
	now      func() time.Time
	mu       sync.Mutex
}

// NewTrafficSampler returns a sampler.
func NewTrafficSampler(store *Store, counters core.TrafficCounterReader,
	probe traffic.ProcessIdentityProbe, nodeID string, maxBatches int, now func() time.Time) (*TrafficSampler, error) {
	if store == nil || counters == nil || probe == nil || nodeID == "" {
		return nil, fmt.Errorf("agent: traffic sampler dependencies are incomplete")
	}
	if maxBatches <= 0 {
		maxBatches = 10000
	}
	if now == nil {
		now = time.Now
	}
	return &TrafficSampler{store: store, counters: counters, probe: probe,
		nodeID: nodeID, max: maxBatches, now: now}, nil
}

// Sample records one local counter snapshot.
func (s *TrafficSampler) Sample(ctx context.Context) (*agentproto.TrafficBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	identity, err := s.probe.Probe(ctx)
	epochID, lastSequence, seqErr := s.store.TrafficSequence(ctx)
	if err != nil || identity.PID == 0 {
		gap, err := s.gapBatch(ctx, epochID, lastSequence+1, now, "AGENT_EPOCH_LOST",
			agentproto.ProcessIdentity{})
		if err != nil {
			return nil, err
		}
		return gap, nil
	}
	newIdentity := agentproto.ProcessIdentity{
		PID: identity.PID, BootID: identity.BootID, StartTicks: identity.StartTicks,
		ProcessStartedMs: identity.StartedAt.UnixMilli(), UptimeSeconds: identity.UptimeSeconds,
	}
	epochID = trafficEpochID(s.nodeID, newIdentity)
	sequence := lastSequence + 1
	if seqErr != nil {
		return nil, seqErr
	}
	snapshot, readErr := s.counters.ReadUserCounters(ctx)
	if readErr != nil {
		gap, err := s.gapBatch(ctx, epochID, sequence, now, "COLLECTOR_PAUSED", newIdentity)
		if err != nil {
			return nil, err
		}
		return gap, nil
	}
	counterMap := map[string][2]int64{}
	for _, item := range snapshot.Counters {
		values := counterMap[item.RuntimeKey]
		if item.Direction == core.DirectionUplink {
			values[0] = int64(item.Bytes)
		} else if item.Direction == core.DirectionDownlink {
			values[1] = int64(item.Bytes)
		}
		counterMap[item.RuntimeKey] = values
	}
	counters := make([]agentproto.Counter, 0, len(counterMap))
	for key, values := range counterMap {
		if len(key) < 3 || key[:3] != "nd:" {
			continue
		}
		counters = append(counters, agentproto.Counter{
			RuntimeKey: key, Uplink: values[0], Downlink: values[1],
		})
	}
	batch := agentproto.TrafficBatch{
		NodeID: s.nodeID, AgentEpochID: epochID, Sequence: sequence,
		SampledAtMs: now.UnixMilli(), Identity: newIdentity, Counters: counters,
	}
	batch.SHA256 = agentproto.TrafficBatchDigest(batch)
	if _, err := s.store.EnqueueTrafficBatch(ctx, batch, s.max); err != nil {
		return nil, err
	}
	if err := s.store.SetTrafficSequence(ctx, epochID, sequence); err != nil {
		return nil, err
	}
	return &batch, nil
}

func (s *TrafficSampler) gapBatch(ctx context.Context, epochID string, sequence int64,
	now time.Time, reason string, identity agentproto.ProcessIdentity) (*agentproto.TrafficBatch, error) {
	if epochID == "" {
		epochID = trafficEpochID(s.nodeID, identity)
	}
	batch := agentproto.TrafficBatch{
		NodeID: s.nodeID, AgentEpochID: epochID, Sequence: sequence,
		SampledAtMs: now.UnixMilli(), Identity: identity,
		Gap: &agentproto.TrafficGapMarker{
			Reason: reason, StartedAtMs: now.Add(-5 * time.Second).UnixMilli(), EndedAtMs: now.UnixMilli(),
		},
	}
	batch.SHA256 = agentproto.TrafficBatchDigest(batch)
	if _, err := s.store.EnqueueTrafficBatch(ctx, batch, s.max); err != nil {
		return nil, err
	}
	if err := s.store.SetTrafficSequence(ctx, epochID, sequence); err != nil {
		return nil, err
	}
	return &batch, nil
}

// UploadPending sends up to 100 pending batches and deletes acknowledged rows.
func (s *TrafficSampler) UploadPending(ctx context.Context, client *Client) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batches, err := s.store.PendingTrafficBatches(ctx, agentproto.MaxTrafficBatches)
	if err != nil || len(batches) == 0 {
		return 0, err
	}
	uploaded := 0
	for _, batch := range batches {
		response, err := client.UploadTraffic(ctx, agentproto.TrafficUploadRequest{
			NodeID: s.nodeID, Batches: []agentproto.TrafficBatch{batch},
		})
		if err != nil {
			var controlErr *ControlError
			if !errors.As(err, &controlErr) || !permanentTrafficRejection(controlErr.Code) {
				return uploaded, err
			}
			// A permanently rejected oldest batch must not head-of-line block
			// all later samples. Removing it makes the next sequence expose an
			// explicit AGENT_SEQUENCE_GAP at Control.
			if err := s.store.MarkTrafficUploaded(ctx, []agentproto.TrafficAck{{
				AgentEpochID: batch.AgentEpochID, Sequence: batch.Sequence,
			}}); err != nil {
				return uploaded, err
			}
			continue
		}
		if err := s.store.MarkTrafficUploaded(ctx, response.Acks); err != nil {
			return uploaded, err
		}
		uploaded += len(response.Acks)
	}
	return uploaded, nil
}

func permanentTrafficRejection(code string) bool {
	switch code {
	case "STALE_BATCH", "BATCH_DIGEST_MISMATCH", "INVALID_BATCH":
		return true
	default:
		return false
	}
}

// Backlog returns the pending batch count.
func (s *TrafficSampler) Backlog(ctx context.Context) (int, error) {
	return s.store.TrafficBacklog(ctx)
}

// SampleResult converts a sample into the command result DTO.
func (s *TrafficSampler) SampleResult(ctx context.Context) agentproto.CollectTrafficResult {
	batch, err := s.Sample(ctx)
	backlog, _ := s.Backlog(ctx)
	if err != nil || batch == nil {
		return agentproto.CollectTrafficResult{Sampled: false, Backlog: backlog, SampledAtMs: s.now().UnixMilli()}
	}
	return agentproto.CollectTrafficResult{
		Sampled: true, EpochID: batch.AgentEpochID, Sequence: batch.Sequence,
		Backlog: backlog, SampledAtMs: batch.SampledAtMs,
	}
}

func trafficEpochID(nodeID string, identity agentproto.ProcessIdentity) string {
	// BootID and StartTicks are the stable Linux process identity. StartedAt is
	// derived from two separate clock reads and can vary by milliseconds on
	// every probe, so it must never participate in an epoch key.
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", nodeID,
		identity.BootID, identity.StartTicks)))
	return hex.EncodeToString(sum[:16])
}
