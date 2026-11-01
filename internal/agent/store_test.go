package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"netdock/internal/agentproto"
)

func agentCommand(id string, fencing int64) agentproto.Command {
	payload := json.RawMessage(`{"n":1}`)
	return agentproto.Command{
		ID: id, NodeID: "node-1", Type: agentproto.CommandObserveStatus,
		PayloadSchemaVersion: 1, Generation: 1, FencingToken: fencing,
		DeadlineMs: 9_999_999_999_999, Payload: payload,
		PayloadSHA256: agentproto.Digest(payload),
	}
}

func TestStoreDeduplicatesAndEncryptsCommandContent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	info, err := os.Stat(filepath.Join(dir, "agent.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("agent key permissions: %v %v", info, err)
	}
	command := agentCommand("cmd-1", 1)
	record, execute, err := store.AcceptCommand(context.Background(), command)
	if err != nil || !execute || record.State != LocalReceived {
		t.Fatalf("accept = %+v execute=%v err=%v", record, execute, err)
	}
	var ciphertext []byte
	if err := store.db.QueryRow(`SELECT payload_ciphertext FROM agent_commands WHERE command_id='cmd-1'`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) == string(command.Payload) || len(ciphertext) == 0 {
		t.Fatal("payload is not encrypted at rest")
	}
	duplicate, execute, err := store.AcceptCommand(context.Background(), command)
	if err != nil || execute || duplicate.CommandID != command.ID {
		t.Fatalf("duplicate = %+v execute=%v err=%v", duplicate, execute, err)
	}
	if _, _, err := store.AcceptCommand(context.Background(), agentCommand("cmd-old", 0)); !errors.Is(err, ErrStaleFencing) {
		t.Fatalf("stale fencing = %v", err)
	}
	bad := agentCommand("cmd-bad", 2)
	bad.Payload = json.RawMessage(`{"n":2}`)
	if _, _, err := store.AcceptCommand(context.Background(), bad); !errors.Is(err, ErrPayloadDigest) {
		t.Fatalf("bad digest = %v", err)
	}
}

func TestStoreRecoversRunningAsUnknownAndReportsOnce(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "agent"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	command := agentCommand("cmd-crash", 1)
	if _, execute, err := store.AcceptCommand(ctx, command); err != nil || !execute {
		t.Fatalf("accept: %v", err)
	}
	if err := store.MarkRunning(ctx, command.ID); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.RecoverRunning(ctx); err != nil || changed != 1 {
		t.Fatalf("recover = %d, %v", changed, err)
	}
	result, err := store.UnreportedResult(ctx)
	if err != nil || result == nil || result.State != LocalUnknown || result.ErrorCode != "AGENT_RESTARTED" {
		t.Fatalf("unreported = %+v, %v", result, err)
	}
	if err := store.MarkReported(ctx, command.ID); err != nil {
		t.Fatal(err)
	}
	if next, err := store.UnreportedResult(ctx); err != nil || next != nil {
		t.Fatalf("second unreported = %+v, %v", next, err)
	}
}

func TestStoreFinishPersistsEncryptedResult(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "agent"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	command := agentCommand("cmd-result", 1)
	if _, _, err := store.AcceptCommand(ctx, command); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRunning(ctx, command.ID); err != nil {
		t.Fatal(err)
	}
	result := json.RawMessage(`{"healthy":true}`)
	if err := store.Finish(ctx, command.ID, LocalSucceeded, result, agentproto.Digest(result), ""); err != nil {
		t.Fatal(err)
	}
	unreported, err := store.UnreportedResult(ctx)
	if err != nil || unreported == nil || string(unreported.Result) != string(result) {
		t.Fatalf("unreported = %+v, %v", unreported, err)
	}
	var ciphertext []byte
	if err := store.db.QueryRow(`SELECT result_ciphertext FROM agent_commands WHERE command_id=?`, command.ID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) == string(result) {
		t.Fatal("result is not encrypted at rest")
	}
	if err := store.MarkReported(ctx, command.ID); err != nil {
		t.Fatal(err)
	}
	if count, err := store.PendingResultCount(ctx); err != nil || count != 0 {
		t.Fatalf("pending results = %d, %v", count, err)
	}
}

func TestStoreRecordsRejectionForControl(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "agent"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	command := agentCommand("cmd-rejected", 1)
	record, err := store.RecordRejected(ctx, command, "STALE_FENCING")
	if err != nil || record.State != LocalFailed || record.ErrorCode != "STALE_FENCING" {
		t.Fatalf("rejected = %+v, %v", record, err)
	}
	unreported, err := store.UnreportedResult(ctx)
	if err != nil || unreported == nil || unreported.CommandID != command.ID {
		t.Fatalf("unreported = %+v, %v", unreported, err)
	}
}
