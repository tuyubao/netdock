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
	var observedAt int64
	if err := f.control.db.QueryRow(`SELECT observed_at_ms FROM usage_ledger ORDER BY id DESC LIMIT 1`).Scan(&observedAt); err != nil {
		t.Fatal(err)
	}
	if observedAt != second.SampledAtMs {
		t.Fatalf("ledger observed_at_ms = %d, want Agent sample time %d", observedAt, second.SampledAtMs)
	}
	var retainedPayload string
	if err := f.control.db.QueryRow(`SELECT payload_json FROM agent_traffic_batches
		WHERE agent_epoch_id = ? AND sequence = ?`, second.AgentEpochID, second.Sequence).Scan(&retainedPayload); err != nil {
		t.Fatal(err)
	}
	if retainedPayload != "{}" {
		t.Fatalf("applied batch retained payload %q", retainedPayload)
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
	var pendingRejected int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM agent_traffic_batches WHERE state='PENDING'`).Scan(&pendingRejected); err != nil {
		t.Fatal(err)
	}
	if pendingRejected != 0 {
		t.Fatalf("permanently rejected batches left pending = %d", pendingRejected)
	}
	tampered := batch("epoch-a", 6, base+25000, 210)
	tampered.SHA256 = "deadbeef"
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{tampered}); !errors.Is(err, ErrTrafficDigest) {
		t.Fatalf("tampered ingest = %v", err)
	}
}

func TestTrafficIngestRejectsForeignNodeCredentialAndInvalidBatchBeforePersistence(t *testing.T) {
	f := newRemoteFixture(t)
	repo := traffic.NewRepository(f.control.db)
	epochs, _ := traffic.NewEpochManager(repo, nil)
	ingest, _ := NewTrafficIngest(f.control.db, repo, epochs, func() time.Time { return f.control.now })
	if _, err := f.control.db.Exec(`INSERT INTO nodes (id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms) VALUES ('node-2','node-2','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.control.db.Exec(`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms) VALUES ('ib-2','node-2','two','trojan',1,'0.0.0.0',9443,'{}','{}',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.control.db.Exec(`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,credential_verified,generation,created_at_ms,updated_at_ms) SELECT 'cred-2',user_id,'ib-2',protocol,'nd:foreign',secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,credential_verified,generation,created_at_ms,updated_at_ms FROM user_credentials LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	identity := agentproto.ProcessIdentity{PID: 41, BootID: "boot", StartTicks: 5, ProcessStartedMs: f.control.now.Add(-time.Hour).UnixMilli()}
	foreign := agentproto.TrafficBatch{NodeID: f.nodeID, AgentEpochID: "epoch-a", Sequence: 1, SampledAtMs: f.control.now.UnixMilli(), Identity: identity, Counters: []agentproto.Counter{{RuntimeKey: "nd:foreign", Uplink: 50}}}
	foreign.SHA256 = agentproto.TrafficBatchDigest(foreign)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{foreign}); err != nil {
		t.Fatal(err)
	}
	foreign.Sequence = 2
	foreign.SampledAtMs = f.control.now.Add(time.Second).UnixMilli()
	foreign.Counters[0].Uplink = 75
	foreign.SHA256 = agentproto.TrafficBatchDigest(foreign)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{foreign}); err != nil {
		t.Fatal(err)
	}
	var foreignLedger int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM usage_ledger WHERE credential_id='cred-2'`).Scan(&foreignLedger); err != nil {
		t.Fatal(err)
	}
	if foreignLedger != 0 {
		t.Fatalf("foreign credential ledger rows = %d", foreignLedger)
	}

	invalid := agentproto.TrafficBatch{NodeID: f.nodeID, AgentEpochID: "epoch-a", Sequence: 3, SampledAtMs: f.control.now.Add(2 * time.Second).UnixMilli(), Identity: identity, Counters: []agentproto.Counter{{RuntimeKey: "nd:foreign", Uplink: -1}}}
	invalid.SHA256 = agentproto.TrafficBatchDigest(invalid)
	if _, err := ingest.Ingest(context.Background(), f.nodeID, []agentproto.TrafficBatch{invalid}); !errors.Is(err, ErrTrafficBatchSize) {
		t.Fatalf("invalid = %v", err)
	}
	var persisted int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM agent_traffic_batches WHERE sequence=3`).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted != 0 {
		t.Fatalf("invalid batch persisted = %d", persisted)
	}
}

func TestTrafficIngestCleanupAppliedBeforeIsBounded(t *testing.T) {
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
	for i, appliedAt := range []int64{1000, 2000, 3000} {
		if _, err := f.control.db.Exec(`INSERT INTO agent_traffic_batches
			(node_id, agent_epoch_id, sequence, sampled_at_ms, payload_sha256, payload_json, state, received_at_ms, applied_at_ms)
			VALUES (?, 'cleanup-epoch', ?, ?, ?, '{}', 'APPLIED', ?, ?)`,
			f.nodeID, i+1, appliedAt, appliedAt, appliedAt, appliedAt, appliedAt); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := ingest.CleanupAppliedBefore(context.Background(), 2500, 1)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	var remainingOld int
	if err := f.control.db.QueryRow(`SELECT COUNT(*) FROM agent_traffic_batches WHERE applied_at_ms < 2500`).Scan(&remainingOld); err != nil {
		t.Fatal(err)
	}
	if remainingOld != 1 {
		t.Fatalf("old rows remaining = %d, want 1", remainingOld)
	}
}
