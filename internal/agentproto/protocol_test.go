package agentproto

import (
	"encoding/json"
	"testing"
)

func TestCommandResultValidateAcceptsOnlyTerminalDigestedResults(t *testing.T) {
	payload := json.RawMessage(`{"ok":true}`)
	valid := CommandResult{CommandID: "c", NodeID: "n", State: StateSucceeded,
		Result: payload, ResultSHA256: Digest(payload)}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid result: %v", err)
	}
	for _, mutate := range []func(*CommandResult){
		func(r *CommandResult) { r.CommandID = "" },
		func(r *CommandResult) { r.NodeID = "" },
		func(r *CommandResult) { r.State = StateLeased },
		func(r *CommandResult) { r.ResultSHA256 = "deadbeef" },
		func(r *CommandResult) { r.Result = make([]byte, MaxPayloadBytes+1) },
	} {
		copied := valid
		mutate(&copied)
		if err := copied.Validate(); err == nil {
			t.Fatalf("invalid result was accepted: %+v", copied)
		}
	}
}

func TestTrafficBatchDigestIsStableAndFieldSensitive(t *testing.T) {
	batch := TrafficBatch{NodeID: "n", AgentEpochID: "e", Sequence: 1,
		SampledAtMs: 100, Identity: ProcessIdentity{PID: 1, BootID: "b", StartTicks: 2},
		Counters: []Counter{{RuntimeKey: "nd:1", Uplink: 3, Downlink: 4}}}
	digest := TrafficBatchDigest(batch)
	batch.SHA256 = digest
	if TrafficBatchDigest(batch) != digest {
		t.Fatal("the digest depends on its own SHA256 field")
	}
	batch.Counters[0].Uplink++
	if TrafficBatchDigest(batch) == digest {
		t.Fatal("a counter change did not change the digest")
	}
}

func TestTrafficBatchDigestDoesNotDependOnMapOrdering(t *testing.T) {
	first := TrafficBatch{NodeID: "n", AgentEpochID: "e", Sequence: 1, SampledAtMs: 1,
		Counters: []Counter{{RuntimeKey: "a", Uplink: 1}, {RuntimeKey: "b", Downlink: 2}}}
	second := TrafficBatch{NodeID: "n", AgentEpochID: "e", Sequence: 1, SampledAtMs: 1,
		Counters: []Counter{{RuntimeKey: "a", Uplink: 1}, {RuntimeKey: "b", Downlink: 2}}}
	if TrafficBatchDigest(first) != TrafficBatchDigest(second) {
		t.Fatal("the same payload produced different digests")
	}
}

func FuzzCommandResultValidate(f *testing.F) {
	f.Add([]byte(`{"command_id":"c","node_id":"n","state":"SUCCEEDED","result":{"ok":true},"result_sha256":""}`))
	f.Add([]byte(`not json`))
	f.Add([]byte(`{"state":"LEASED"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var result CommandResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return
		}
		_ = result.Validate() // must never panic
	})
}

func FuzzValidatePayload(f *testing.F) {
	f.Add([]byte(`{"a":1}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, raw []byte) {
		_ = ValidatePayload(raw) // bounded and panic-free
	})
}

func FuzzNodeURI(f *testing.F) {
	f.Add("node-1")
	f.Fuzz(func(t *testing.T, node string) {
		uri := NodeURI(node)
		if uri == "" {
			t.Fatal("empty URI")
		}
	})
}
