package control

import (
	"context"
	"errors"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/traffic"
)

func TestTrafficIngestIsIdempotentAndMarksGaps(t *testing.T) {
	f := newRemoteFixture(t)
	repo := traffic.NewRepository(f.control.db)
	epochs, err := traffic.NewEpochManager(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	ingest, err := NewTrafficIngest(f.control.db, repo, epochs, func() time.Time { return f.control.now })
	if err != nil {
		t.Fatal(err)
	}
	var runtimeKey string
	if err := f.control.db.QueryRow(`SELECT runtime_key FROM user_credentials LIMIT 1`).Scan(&runtimeKey); err != nil {
		t.Fatal(err)
	}
	identity := agentproto.ProcessIdentity{PID: 41, BootID: "boot", StartTicks: 5,
		ProcessStartedMs: f.control.now.Add(-time.Hour).UnixMilli()}
	base := f.control.now.UnixMilli()
	batch := func(epoch string, sequence int64, sampled int64, uplink int64) agentproto.TrafficBatch {
		b := agentproto.TrafficBatch{
			NodeID: f.nodeID, AgentEpochID: epoch, Sequence: sequence,
			SampledAtMs: sampled, Identity: identity,
			Counters: []agentproto.Counter{{RuntimeKey: runtimeKey, Uplink: uplink}},
		}
		b.SHA256 = agentproto.TrafficBatchDigest(b)
		return b
	}
	first := batch("epoch-a", 1, base, 100)
	response, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{first})
	if err != nil || len(response.Acks) != 1 {
		t.Fatalf("first ingest = %+v, %v", response, err)
	}
	var ledgerCount int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&ledgerCount); err != nil {
		t.Fatal(err)
	}
	// The first observation of a pre-existing counter is an UNKNOWN_TAKEOVER
	// baseline: no pre-Agent traffic is attributed to the ledger.
	if ledgerCount != 0 {
		t.Fatalf("first observation ledger entries = %d, want 0", ledgerCount)
	}
	var takeoverGaps int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE reason='UNKNOWN_TAKEOVER_BASELINE'`).Scan(&takeoverGaps); err != nil {
		t.Fatal(err)
	}
	if takeoverGaps == 0 {
		t.Fatal("the unknown baseline was not recorded as a gap")
	}
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{first}); err != nil {
		t.Fatalf("duplicate ingest: %v", err)
	}
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&ledgerCount); err != nil {
		t.Fatal(err)
	}
	if ledgerCount != 0 {
		t.Fatalf("duplicate ingest added ledger rows: %d", ledgerCount)
	}
	second := batch("epoch-a", 2, base+5000, 150)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{second}); err != nil {
		t.Fatal(err)
	}
	var delta int64
	if err := f.control.db.QueryRow(`SELECT delta_bytes FROM usage_ledger ORDER BY observed_at_ms DESC LIMIT 1`).Scan(&delta); err != nil {
		t.Fatal(err)
	}
	if delta != 50 {
		t.Fatalf("second delta = %d, want 50", delta)
	}
	// Sequence 4 arrives while 3 is missing: a visible gap, then apply.
	fourth := batch("epoch-a", 4, base+15000, 180)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{fourth}); err != nil {
		t.Fatal(err)
	}
	var sequenceGaps int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE reason='AGENT_SEQUENCE_GAP'`).Scan(&sequenceGaps); err != nil {
		t.Fatal(err)
	}
	if sequenceGaps != 1 {
		t.Fatalf("sequence gaps = %d", sequenceGaps)
	}
	// A cache overflow marker is persisted as a gap too.
	overflow := batch("epoch-a", 5, base+20000, 190)
	overflow.Counters = nil
	overflow.Gap = &agentproto.TrafficGapMarker{Reason: "AGENT_CACHE_OVERFLOW",
		StartedAtMs: base + 16000, EndedAtMs: base + 20000}
	overflow.SHA256 = agentproto.TrafficBatchDigest(overflow)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{overflow}); err != nil {
		t.Fatal(err)
	}
	var overflowGaps int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM traffic_gaps WHERE reason='AGENT_CACHE_OVERFLOW'`).Scan(&overflowGaps); err != nil {
		t.Fatal(err)
	}
	if overflowGaps != 1 {
		t.Fatalf("overflow gaps = %d", overflowGaps)
	}
	// A stale sample from an older epoch is rejected.
	stale := batch("epoch-old", 1, base-10000, 200)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{stale}); !errors.Is(err, ErrStaleTrafficBatch) {
		t.Fatalf("stale ingest = %v", err)
	}
	tampered := batch("epoch-a", 6, base+25000, 210)
	tampered.SHA256 = "deadbeef"
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{tampered}); !errors.Is(err, ErrTrafficDigest) {
		t.Fatalf("tampered ingest = %v", err)
	}
}
