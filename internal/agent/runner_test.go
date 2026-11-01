package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"netdock/internal/agentproto"
)

type countingExecutor struct {
	calls  int
	result agentproto.CommandResult
}

func (c *countingExecutor) Execute(_ context.Context, command agentproto.Command) agentproto.CommandResult {
	c.calls++
	if c.result.CommandID == "" {
		return agentproto.CommandResult{CommandID: command.ID, NodeID: command.NodeID,
			State: agentproto.StateSucceeded, Result: json.RawMessage(`{}`)}
	}
	return c.result
}

func runnerFixture(t *testing.T) (*Runner, *Store, *countingExecutor) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	executor := &countingExecutor{}
	runner := &Runner{cfg: Config{NodeID: "node-1"}, store: store, exec: executor,
		logger: discardAgentLogger(), now: time.Now}
	return runner, store, executor
}

func commandFor(t *testing.T, id string, fencing int64, kind agentproto.CommandType) agentproto.Command {
	t.Helper()
	payload := agentproto.EmptyPayload
	command := agentproto.Command{ID: id, NodeID: "node-1", Type: kind,
		PayloadSchemaVersion: 1, Generation: 1, FencingToken: fencing,
		DeadlineMs: time.Now().Add(time.Hour).UnixMilli(), Payload: payload,
		PayloadSHA256: agentproto.Digest(payload)}
	return command
}

func discardAgentLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunnerRejectsInvalidCommandsFailClosed(t *testing.T) {
	runner, store, executor := runnerFixture(t)
	ctx := context.Background()
	cases := []struct {
		name   string
		change func(*agentproto.Command)
		code   string
	}{
		{"wrong node", func(c *agentproto.Command) { c.NodeID = "node-2" }, "NODE_MISMATCH"},
		{"wrong schema", func(c *agentproto.Command) { c.PayloadSchemaVersion = 9 }, "UNSUPPORTED_SCHEMA"},
		{"unknown type", func(c *agentproto.Command) { c.Type = "SHELL" }, "UNSUPPORTED_COMMAND"},
		{"expired", func(c *agentproto.Command) { c.DeadlineMs = time.Now().Add(-time.Minute).UnixMilli() }, "DEADLINE_EXPIRED"},
		{"tampered payload", func(c *agentproto.Command) { c.PayloadSHA256 = "deadbeef" }, "PAYLOAD_DIGEST_MISMATCH"},
	}
	for index, testCase := range cases {
		command := commandFor(t, "invalid-"+string(rune('a'+index)), int64(index+1), agentproto.CommandObserveStatus)
		testCase.change(&command)
		if err := runner.handleCommand(ctx, command); err != nil {
			t.Fatalf("%s: %v", testCase.name, err)
		}
		result, err := store.UnreportedResult(ctx)
		if err != nil || result == nil || result.ErrorCode != testCase.code {
			t.Fatalf("%s result = %+v, %v", testCase.name, result, err)
		}
		_ = store.MarkReported(ctx, result.CommandID)
	}
	if executor.calls != 0 {
		t.Fatalf("executor ran %d invalid commands", executor.calls)
	}
}

func TestRunnerStaleFencingAndDuplicateDedup(t *testing.T) {
	runner, store, executor := runnerFixture(t)
	ctx := context.Background()
	first := commandFor(t, "cmd-first", 10, agentproto.CommandObserveStatus)
	if err := runner.handleCommand(ctx, first); err != nil {
		t.Fatal(err)
	}
	if executor.calls != 1 {
		t.Fatalf("calls = %d", executor.calls)
	}
	if first, err := store.UnreportedResult(ctx); err != nil || first == nil || first.CommandID != "cmd-first" {
		t.Fatalf("first unreported = %+v, %v", first, err)
	} else if err := store.MarkReported(ctx, "cmd-first"); err != nil {
		t.Fatal(err)
	}
	// A duplicate command ID is never executed again.
	if err := runner.handleCommand(ctx, first); err != nil {
		t.Fatal(err)
	}
	if executor.calls != 1 {
		t.Fatalf("duplicate executed again: %d", executor.calls)
	}
	// A new command with a lower fencing token is rejected.
	old := commandFor(t, "cmd-old", 9, agentproto.CommandRestartCore)
	if err := runner.handleCommand(ctx, old); err != nil {
		t.Fatal(err)
	}
	result, err := store.UnreportedResult(ctx)
	if err != nil || result == nil || result.CommandID != old.ID || result.ErrorCode != "STALE_FENCING" {
		t.Fatalf("stale result = %+v, %v", result, err)
	}
	if executor.calls != 1 {
		t.Fatalf("stale command executed: %d", executor.calls)
	}
}

func TestRunnerNormalizesInvalidExecutorResult(t *testing.T) {
	runner, store, executor := runnerFixture(t)
	executor.result = agentproto.CommandResult{CommandID: "different-command", NodeID: "node-1",
		State: agentproto.StateSucceeded}
	command := commandFor(t, "cmd-invalid-result", 1, agentproto.CommandObserveStatus)
	if err := runner.handleCommand(context.Background(), command); err != nil {
		t.Fatal(err)
	}
	result, err := store.UnreportedResult(context.Background())
	if err != nil || result == nil || result.State != LocalFailed || result.ErrorCode != "INVALID_EXECUTOR_RESULT" {
		t.Fatalf("result = %+v, %v", result, err)
	}
}
