package control

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"netdock/internal/agentproto"
)

func commandFixture(t *testing.T) (*CommandService, *controlFixture) {
	t.Helper()
	f := newControlFixture(t)
	if _, err := f.db.Exec(`UPDATE nodes SET agent_managed=1 WHERE id=?`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	service, err := NewCommandService(f.db, controlKeyring(t), nil, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return service, f
}

func TestCommandEnqueueLeaseAndIdempotentResult(t *testing.T) {
	service, f := commandFixture(t)
	command, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandApplyConfig, Generation: 3,
		Payload: map[string]any{"config": "secret-config", "generation": 3},
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if command.State != agentproto.StatePending || command.FencingToken != 1 ||
		command.PayloadSHA256 != agentproto.Digest(command.Payload) {
		t.Fatalf("command = %+v", command)
	}
	var ciphertext, nonce []byte
	if err := f.db.QueryRow(`SELECT payload_ciphertext, payload_nonce FROM agent_commands WHERE id=?`,
		command.ID).Scan(&ciphertext, &nonce); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) == 0 || len(nonce) == 0 {
		t.Fatal("payload is not encrypted")
	}
	leased, err := service.Lease(context.Background(), f.nodeID, time.Second)
	if err != nil || leased == nil {
		t.Fatalf("lease = %+v, %v", leased, err)
	}
	if leased.ID != command.ID || leased.State != agentproto.StateLeased || leased.Attempts != 1 {
		t.Fatalf("leased = %+v", leased)
	}
	if string(leased.Payload) != string(command.Payload) {
		t.Fatalf("payload changed: %s", leased.Payload)
	}
	result := agentproto.CommandResult{
		CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateSucceeded,
		Result: json.RawMessage(`{"healthy":true}`),
	}
	result.ResultSHA256 = agentproto.Digest(result.Result)
	recorded, err := service.RecordResult(context.Background(), f.nodeID, result)
	if err != nil || recorded.State != agentproto.StateSucceeded {
		t.Fatalf("record = %+v, %v", recorded, err)
	}
	if _, err := service.RecordResult(context.Background(), f.nodeID, result); err != nil {
		t.Fatalf("duplicate result is not idempotent: %v", err)
	}
	different := result
	different.Result = json.RawMessage(`{"healthy":false}`)
	different.ResultSHA256 = agentproto.Digest(different.Result)
	if _, err := service.RecordResult(context.Background(), f.nodeID, different); !errors.Is(err, ErrCommandTerminal) {
		t.Fatalf("different terminal result = %v", err)
	}
	if _, err := service.RecordResult(context.Background(), "other-node", result); !errors.Is(err, ErrCommandNodeMismatch) {
		t.Fatalf("wrong node = %v", err)
	}
	if _, err := service.RecordResult(context.Background(), f.nodeID, agentproto.CommandResult{
		CommandID: "missing", NodeID: f.nodeID, State: agentproto.StateSucceeded,
	}); !errors.Is(err, ErrCommandNotFound) {
		t.Fatalf("missing command = %v", err)
	}
	var stored []byte
	if err := f.db.QueryRow(`SELECT result_ciphertext FROM agent_commands WHERE id=?`, command.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if string(stored) == `{"healthy":true}` {
		t.Fatal("command result is stored in plaintext")
	}
}

func TestEnqueueSupersedesPendingAndFences(t *testing.T) {
	service, f := commandFixture(t)
	first, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandApplyConfig, Generation: 1,
		Payload: map[string]any{"n": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandApplyConfig, Generation: 2,
		Payload: map[string]any{"n": 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.FencingToken <= first.FencingToken {
		t.Fatalf("fencing did not increase: %d %d", first.FencingToken, second.FencingToken)
	}
	var state string
	if err := f.db.QueryRow(`SELECT state FROM agent_commands WHERE id=?`, first.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "SUPERSEDED" {
		t.Fatalf("first state = %s", state)
	}
	leased, err := service.Lease(context.Background(), f.nodeID, 200*time.Millisecond)
	if err != nil || leased == nil || leased.ID != second.ID {
		t.Fatalf("leased = %+v, %v", leased, err)
	}
}

func TestExpiredLeaseBecomesUnknownNotRetried(t *testing.T) {
	service, f := commandFixture(t)
	command, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandRestartCore, Generation: 1,
		Payload: map[string]any{"reason": "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Lease(context.Background(), f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	f.advance(31 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	leased, err := service.Lease(ctx, f.nodeID, 500*time.Millisecond)
	if leased != nil {
		t.Fatalf("an expired command was re-leased: %+v", leased)
	}
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("lease error = %v", err)
	}
	var state, code string
	if err := f.db.QueryRow(`SELECT state, COALESCE(error_code,'') FROM agent_commands WHERE id=?`,
		command.ID).Scan(&state, &code); err != nil {
		t.Fatal(err)
	}
	if state != "UNKNOWN" || code != "LEASE_EXPIRED" {
		t.Fatalf("state=%s code=%s", state, code)
	}
}

func TestCommandRejectsTamperedResultAndUnknownTypes(t *testing.T) {
	service, f := commandFixture(t)
	if _, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: "SHELL", Payload: map[string]any{},
	}); err == nil {
		t.Fatal("unknown command type was accepted")
	}
	command, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandObserveStatus, Payload: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Lease(context.Background(), f.nodeID, time.Second); err != nil {
		t.Fatal(err)
	}
	result := agentproto.CommandResult{
		CommandID: command.ID, NodeID: f.nodeID, State: agentproto.StateSucceeded,
		Result: json.RawMessage(`{"ok":true}`), ResultSHA256: "deadbeef",
	}
	if _, err := service.RecordResult(context.Background(), f.nodeID, result); err == nil {
		t.Fatal("tampered result digest was accepted")
	}
}

func TestCommandRequiresManagedLiveNodeAndListHidesContent(t *testing.T) {
	service, f := commandFixture(t)
	if _, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: "missing", Type: agentproto.CommandObserveStatus, Payload: map[string]any{},
	}); !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("missing node = %v", err)
	}
	if _, err := f.db.Exec(`UPDATE nodes SET agent_status='REVOKED' WHERE id=?`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandObserveStatus, Payload: map[string]any{},
	}); !errors.Is(err, ErrAgentUnauthorized) {
		t.Fatalf("revoked node = %v", err)
	}
	if _, err := f.db.Exec(`UPDATE nodes SET agent_status='ONLINE' WHERE id=?`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	command, err := service.Enqueue(context.Background(), EnqueueRequest{
		NodeID: f.nodeID, Type: agentproto.CommandObserveStatus,
		Payload: map[string]any{"secret": "should-not-list"},
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := service.List(context.Background(), f.nodeID, "", 10)
	if err != nil || len(list) != 1 || list[0].ID != command.ID || len(list[0].Payload) != 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}
