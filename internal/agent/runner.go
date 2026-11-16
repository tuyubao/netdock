package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/operations"
)

// Executor performs one fixed command. It must not reach the network except
// through the fixed local capabilities (Xray API, systemd, controlled files).
type Executor interface {
	Execute(ctx context.Context, command agentproto.Command) agentproto.CommandResult
}

// RunnerConfig wires the Agent loop.
type RunnerConfig struct {
	Config   Config
	Store    *Store
	Executor Executor
	Traffic  *TrafficSampler
	Logger   *slog.Logger
	Now      func() time.Time
}

// Runner owns polling, journaling and certificate renewal.
type Runner struct {
	cfg     Config
	store   *Store
	exec    Executor
	traffic *TrafficSampler
	logger  *slog.Logger
	now     func() time.Time

	mu     sync.Mutex
	client *Client
}

// NewRunner returns a runner. The Agent must already hold a client identity.
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if cfg.Store == nil {
		return nil, errors.New("agent: store is required")
	}
	if cfg.Executor == nil {
		return nil, errors.New("agent: executor is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	client, err := NewClient(cfg.Config)
	if err != nil {
		return nil, err
	}
	return &Runner{cfg: cfg.Config, store: cfg.Store, exec: cfg.Executor,
		traffic: cfg.Traffic, logger: logger, now: now, client: client}, nil
}

// Capabilities returns the fixed local capability declaration.
func Capabilities() agentproto.Capabilities {
	return agentproto.Capabilities{
		CoreType: "xray", Protocols: []string{"trojan", "vless"},
		CommandTypes: []agentproto.CommandType{
			agentproto.CommandObserveStatus, agentproto.CommandReconcileUsers,
			agentproto.CommandApplyConfig, agentproto.CommandRestartCore,
			agentproto.CommandRunDiagnostic, agentproto.CommandCollectTraffic,
		},
		Traffic: true, TLSVersion: "TLS1.3",
	}
}

// Run polls until the context ends. It recovers interrupted commands as
// UNKNOWN before the first poll.
func (r *Runner) Run(ctx context.Context) error {
	if recovered, err := r.store.RecoverRunning(ctx); err != nil {
		return err
	} else if recovered > 0 {
		r.logger.Warn("agent recovered interrupted commands as UNKNOWN", slog.Int64("count", recovered))
	}
	go r.renewalLoop(ctx)
	if r.traffic != nil {
		go r.trafficLoop(ctx)
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		next, err := r.pollOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.logger.Warn("agent poll failed", slog.String("error", err.Error()))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
			continue
		}
		backoff = time.Second
		if next {
			continue
		}
	}
}

// pollOnce sends one poll. It reports whether work was processed.
func (r *Runner) pollOnce(ctx context.Context) (bool, error) {
	last, err := r.store.UnreportedResult(ctx)
	if err != nil {
		return false, err
	}
	backlog := 0
	if r.traffic != nil {
		backlog, _ = r.traffic.Backlog(ctx)
	}
	request := agentproto.PollRequest{
		NodeID: r.cfg.NodeID, AgentVersion: r.cfg.AgentVersion,
		Capabilities: Capabilities(), TrafficBacklog: backlog,
	}
	host := operations.ObserveHost(ctx)
	request.Host = &agentproto.HostSnapshot{Available: host.Available, ObservedAtMs: host.ObservedAtMs, CPUUsagePercent: host.CPUUsagePercent, MemoryUsedBytes: host.MemoryUsedBytes, MemoryTotalBytes: host.MemoryTotalBytes, StorageUsedBytes: host.StorageUsedBytes, StorageTotalBytes: host.StorageTotalBytes, NetworkUpBps: host.NetworkUpBps, NetworkDownBps: host.NetworkDownBps}
	if last != nil {
		request.LastResult = &agentproto.CommandResult{
			CommandID: last.CommandID, NodeID: r.cfg.NodeID,
			State: controlState(last.State), Result: last.Result,
			ResultSHA256: last.ResultSHA256, ErrorCode: last.ErrorCode,
		}
	}
	fencing, err := r.store.LastFencingToken(ctx)
	if err != nil {
		return false, err
	}
	request.LastFencingToken = fencing
	pollCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	client, err := r.currentClient()
	if err != nil {
		return false, err
	}
	response, err := client.Poll(pollCtx, request)
	if err != nil {
		return false, err
	}
	if response.ResultAcceptedID != "" && last != nil && response.ResultAcceptedID == last.CommandID {
		if err := r.store.MarkReported(ctx, last.CommandID); err != nil {
			return false, err
		}
	}
	if response.Command == nil {
		return last != nil, nil
	}
	return true, r.handleCommand(ctx, *response.Command)
}

func (r *Runner) handleCommand(ctx context.Context, command agentproto.Command) error {
	if command.NodeID != r.cfg.NodeID {
		return r.reject(ctx, command, "NODE_MISMATCH")
	}
	if command.PayloadSchemaVersion != agentproto.SchemaVersion {
		return r.reject(ctx, command, "UNSUPPORTED_SCHEMA")
	}
	if !agentproto.ValidCommandType(command.Type) {
		return r.reject(ctx, command, "UNSUPPORTED_COMMAND")
	}
	if command.DeadlineMs <= r.now().UnixMilli() {
		return r.reject(ctx, command, "DEADLINE_EXPIRED")
	}
	_, execute, err := r.store.AcceptCommand(ctx, command)
	if errors.Is(err, ErrStaleFencing) {
		return r.reject(ctx, command, "STALE_FENCING")
	}
	if errors.Is(err, ErrPayloadDigest) {
		return r.reject(ctx, command, "PAYLOAD_DIGEST_MISMATCH")
	}
	if err != nil {
		return err
	}
	if !execute {
		// A duplicate command is never executed twice. Terminal results are
		// reported by the next poll; in-flight entries are left alone.
		r.logger.Info("agent ignored duplicate command", slog.String("command_id", command.ID))
		return nil
	}
	if err := r.store.MarkRunning(ctx, command.ID); err != nil {
		return err
	}
	execCtx, cancel := context.WithDeadline(ctx, time.UnixMilli(command.DeadlineMs))
	defer cancel()
	result := r.exec.Execute(execCtx, command)
	if result.CommandID == "" {
		result.CommandID = command.ID
	}
	if result.NodeID == "" {
		result.NodeID = r.cfg.NodeID
	}
	if result.CommandID != command.ID || result.NodeID != r.cfg.NodeID ||
		(result.State != agentproto.StateSucceeded && result.State != agentproto.StateFailed &&
			result.State != agentproto.StateUnknown) {
		result = agentproto.CommandResult{CommandID: command.ID, NodeID: r.cfg.NodeID,
			State: agentproto.StateFailed, ErrorCode: "INVALID_EXECUTOR_RESULT"}
	}
	if len(result.Result) > 0 && result.ResultSHA256 == "" {
		result.ResultSHA256 = agentproto.Digest(result.Result)
	}
	localState := LocalSucceeded
	switch result.State {
	case agentproto.StateFailed:
		localState = LocalFailed
	case agentproto.StateUnknown:
		localState = LocalUnknown
	}
	return r.store.Finish(ctx, command.ID, localState, result.Result, result.ResultSHA256, result.ErrorCode)
}

func (r *Runner) reject(ctx context.Context, command agentproto.Command, code string) error {
	if command.ID == "" {
		return nil
	}
	record, err := r.store.RecordRejected(ctx, command, code)
	if err != nil {
		return err
	}
	r.logger.Warn("agent rejected command", slog.String("command_id", record.CommandID),
		slog.String("code", code))
	return nil
}

func (r *Runner) currentClient() (*Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil {
		client, err := NewClient(r.cfg)
		if err != nil {
			return nil, err
		}
		r.client = client
	}
	return r.client, nil
}

func (r *Runner) trafficLoop(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.TrafficIntervalDuration())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := r.traffic.Sample(ctx); err != nil {
				r.logger.Warn("agent traffic sample failed", slog.String("error", err.Error()))
			}
			client, err := r.currentClient()
			if err != nil {
				continue
			}
			if _, err := r.traffic.UploadPending(ctx, client); err != nil {
				r.logger.Warn("agent traffic upload failed", slog.String("error", err.Error()))
			}
		}
	}
}

func (r *Runner) renewalLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.renewIfNeeded(ctx); err != nil {
				r.logger.Warn("agent certificate renewal failed", slog.String("error", err.Error()))
			}
		}
	}
}

func (r *Runner) renewIfNeeded(ctx context.Context) error {
	_, leaf, err := LoadIdentity(r.cfg)
	if err != nil {
		return err
	}
	if r.now().Add(8 * time.Hour).Before(leaf.NotAfter) {
		return nil
	}
	key, csr, err := generateKeyAndCSR(r.cfg.NodeID)
	if err != nil {
		return err
	}
	client, err := r.currentClient()
	if err != nil {
		return err
	}
	bundle, err := client.Renew(ctx, string(csr))
	if err != nil {
		return err
	}
	if bundle.NodeID != r.cfg.NodeID {
		return errors.New("agent: renewal returned another node identity")
	}
	if err := writeIdentity(r.cfg, key, []byte(bundle.CertificatePEM)); err != nil {
		return err
	}
	r.mu.Lock()
	r.client = nil
	r.mu.Unlock()
	r.logger.Info("agent certificate renewed", slog.String("serial", bundle.Serial))
	return nil
}

// CommandResultFromRecord converts a local terminal record for reporting.
func CommandResultFromRecord(nodeID string, record *CommandRecord) agentproto.CommandResult {
	var result json.RawMessage
	if len(record.Result) > 0 {
		result = record.Result
	}
	return agentproto.CommandResult{
		CommandID: record.CommandID, NodeID: nodeID,
		State: controlState(record.State), Result: result,
		ResultSHA256: record.ResultSHA256, ErrorCode: record.ErrorCode,
	}
}

func controlState(local string) agentproto.CommandState {
	switch local {
	case LocalSucceeded:
		return agentproto.StateSucceeded
	case LocalFailed:
		return agentproto.StateFailed
	default:
		return agentproto.StateUnknown
	}
}
