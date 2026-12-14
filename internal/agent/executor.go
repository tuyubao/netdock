package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/health"
	"netdock/internal/inbound"
	"netdock/internal/process"
	"netdock/internal/traffic"
)

// PathValidator validates a localized candidate with the pinned binary.
type PathValidator interface {
	Validate(ctx context.Context, candidatePath string, secrets []string) (core.ValidationReport, error)
}

// VersionProbe observes the pinned binary version.
type VersionProbe interface {
	CoreVersion(ctx context.Context) (string, error)
}

// HealthChecker is the layered post-restart verification.
type HealthChecker interface {
	Check(ctx context.Context, dc health.DeploymentContext) health.HealthReport
}

// LocalExecutorConfig wires the controlled local capabilities. Every field is
// fixed by configuration; a command can never supply a path, command, unit,
// URL or endpoint.
type LocalExecutorConfig struct {
	StateDir       string
	TLSDir         string
	Controller     core.ProcessController
	Users          core.RuntimeUserManager
	Stats          core.TrafficCounterReader
	Validator      PathValidator
	Version        VersionProbe
	HealthFactory  func(serverName string) HealthChecker
	Traffic        *TrafficSampler
	AllowedVersion string
	Now            func() time.Time
}

// LocalExecutor implements the fixed Agent commands against the local core.
type LocalExecutor struct {
	stateDir            string
	tls                 *inbound.TLSResolver
	controller          core.ProcessController
	users               core.RuntimeUserManager
	stats               core.TrafficCounterReader
	validator           PathValidator
	version             VersionProbe
	healthFactory       func(serverName string) HealthChecker
	traffic             *TrafficSampler
	allowedVersion      string
	now                 func() time.Time
	activePath          string
	metaPath            string
	healthRetryInterval time.Duration
	healthRetryTimeout  time.Duration
}

const (
	defaultAgentHealthRetryInterval = 200 * time.Millisecond
	defaultAgentHealthRetryTimeout  = 10 * time.Second
)

type activeMeta struct {
	TemplateSHA256     string                   `json:"template_sha256"`
	Generation         int64                    `json:"generation"`
	Inbounds           []agentproto.InboundSpec `json:"inbounds,omitempty"`
	NodeAdvertisedHost string                   `json:"node_advertised_host,omitempty"`
}

// NewLocalExecutor returns an executor over fixed, injected capabilities.
func NewLocalExecutor(cfg LocalExecutorConfig) (*LocalExecutor, error) {
	if cfg.StateDir == "" || cfg.TLSDir == "" {
		return nil, errors.New("agent: executor state and TLS directories are required")
	}
	if cfg.Controller == nil || cfg.Users == nil || cfg.Stats == nil ||
		cfg.Validator == nil || cfg.Version == nil || cfg.HealthFactory == nil {
		return nil, errors.New("agent: executor capabilities are incomplete")
	}
	resolver, err := inbound.NewTLSResolver(cfg.TLSDir)
	if err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	allowed := cfg.AllowedVersion
	if allowed == "" {
		allowed = "26.10.21"
	}
	configDir := filepath.Join(cfg.StateDir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, err
	}
	return &LocalExecutor{
		stateDir: cfg.StateDir, tls: resolver, controller: cfg.Controller,
		users: cfg.Users, stats: cfg.Stats, validator: cfg.Validator, version: cfg.Version,
		healthFactory: cfg.HealthFactory, traffic: cfg.Traffic, allowedVersion: allowed, now: now,
		activePath: filepath.Join(configDir, "active.json"),
		metaPath:   filepath.Join(configDir, "active.meta.json"),
	}, nil
}

// NewProductionExecutor builds the real systemd/Xray executor for an Agent.
func NewProductionExecutor(store *Store, dataDir, tlsDir, xrayBinaryPath, nodeID string) (*LocalExecutor, *TrafficSampler, error) {
	controller, err := process.NewSystemdController(process.ControllerConfig{})
	if err != nil {
		return nil, nil, err
	}
	identity, err := process.NewSystemdIdentityReader(process.IdentityReaderConfig{})
	if err != nil {
		return nil, nil, err
	}
	return newExecutor(store, dataDir, tlsDir, xrayBinaryPath, nodeID, controller, identity)
}

func newExecutor(store *Store, dataDir, tlsDir, xrayBinaryPath, nodeID string, controller core.ProcessController, identity traffic.ProcessIdentityProbe) (*LocalExecutor, *TrafficSampler, error) {
	version, err := process.NewBinaryVersionProbe(process.VersionProbeConfig{BinaryPath: xrayBinaryPath})
	if err != nil {
		return nil, nil, err
	}
	adapter, err := xray.New(xray.Config{VersionProbe: version})
	if err != nil {
		return nil, nil, err
	}
	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: xrayBinaryPath})
	if err != nil {
		return nil, nil, err
	}
	factory := func(serverName string) HealthChecker {
		checker, err := health.NewChecker(health.CheckerConfig{
			Controller: controller, Version: version, AllowedVersions: xray.SupportedCoreVersions,
			Users: adapter, Stats: adapter, Listeners: &health.ProcListenerInspector{},
			Canary:                    health.NewTLSCanary(health.DefaultCanaryTimeout, serverName, nil),
			AllowUIDOwnershipFallback: true,
		})
		if err != nil {
			return failingHealthChecker{}
		}
		return checker
	}
	if store == nil {
		return nil, nil, errors.New("agent: store is required")
	}
	sampler, err := NewTrafficSampler(store, adapter, identity, nodeID, 10000, nil)
	if err != nil {
		return nil, nil, err
	}
	executor, err := NewLocalExecutor(LocalExecutorConfig{
		StateDir: dataDir, TLSDir: tlsDir, Controller: controller, Users: adapter,
		Stats: adapter, Validator: validator, Version: version, HealthFactory: factory,
		Traffic: sampler,
	})
	if err != nil {
		return nil, nil, err
	}
	return executor, sampler, nil
}

type failingHealthChecker struct{}

func (failingHealthChecker) Check(context.Context, health.DeploymentContext) health.HealthReport {
	return health.HealthReport{Healthy: false}
}

// Execute implements agent.Executor.
func (e *LocalExecutor) Execute(ctx context.Context, command agentproto.Command) agentproto.CommandResult {
	result := func(state agentproto.CommandState, payload any, code string) agentproto.CommandResult {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return agentproto.CommandResult{CommandID: command.ID, NodeID: command.NodeID,
				State: agentproto.StateFailed, ErrorCode: "ENCODE_RESULT_FAILED"}
		}
		return agentproto.CommandResult{CommandID: command.ID, NodeID: command.NodeID,
			State: state, Result: encoded, ResultSHA256: agentproto.Digest(encoded), ErrorCode: code}
	}
	switch command.Type {
	case agentproto.CommandObserveStatus:
		return e.observe(ctx, command, result)
	case agentproto.CommandApplyConfig:
		return e.applyConfig(ctx, command, result)
	case agentproto.CommandReconcileUsers:
		return e.reconcileUsers(ctx, command, result)
	case agentproto.CommandRestartCore:
		return e.restart(ctx, command, result)
	case agentproto.CommandRunDiagnostic:
		return e.diagnostic(ctx, command, result)
	case agentproto.CommandCollectTraffic:
		if e.traffic == nil {
			return result(agentproto.StateFailed, nil, "TRAFFIC_UNAVAILABLE")
		}
		return result(agentproto.StateSucceeded, e.traffic.SampleResult(ctx), "")
	default:
		return result(agentproto.StateFailed, nil, "UNSUPPORTED_COMMAND")
	}
}

func (e *LocalExecutor) loadMeta() (activeMeta, error) {
	raw, err := os.ReadFile(e.metaPath)
	if errors.Is(err, os.ErrNotExist) {
		return activeMeta{}, nil
	}
	if err != nil {
		return activeMeta{}, err
	}
	var meta activeMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return activeMeta{}, fmt.Errorf("agent: active metadata is corrupt")
	}
	return meta, nil
}

func (e *LocalExecutor) writeMeta(meta activeMeta) error {
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileAtomic(e.metaPath, encoded)
}

func (e *LocalExecutor) readActive() ([]byte, error) {
	raw, err := os.ReadFile(e.activePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func (e *LocalExecutor) observe(ctx context.Context, command agentproto.Command,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult) agentproto.CommandResult {
	meta, err := e.loadMeta()
	if err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_META_UNAVAILABLE")
	}
	observation := agentproto.ObserveStatusResult{
		ActiveConfigSHA256: meta.TemplateSHA256, ObservedAtMs: e.now().UnixMilli(),
	}
	status, err := e.controller.Status(ctx)
	if err == nil {
		observation.CoreObserved = true
		observation.CoreRunning = status.Running && status.PID > 0
		observation.PID = status.PID
	}
	if version, err := e.version.CoreVersion(ctx); err == nil {
		observation.Version = version
		observation.VersionVerified = version == e.allowedVersion
	}
	if observation.CoreRunning {
		observation.ObservedUsers = e.listObservedUsers(ctx, meta.Inbounds)
	}
	return result(agentproto.StateSucceeded, observation, "")
}

func (e *LocalExecutor) listObservedUsers(ctx context.Context, inbounds []agentproto.InboundSpec) []agentproto.ObservedUser {
	var observed []agentproto.ObservedUser
	for _, spec := range inbounds {
		if !spec.Enabled {
			continue
		}
		users, err := e.users.ListRuntimeUsers(ctx, spec.Tag)
		if err != nil {
			continue
		}
		for _, user := range users {
			if !strings.HasPrefix(user.RuntimeKey, "nd:") {
				continue
			}
			observed = append(observed, agentproto.ObservedUser{
				InboundTag: spec.Tag, RuntimeKey: user.RuntimeKey, Protocol: string(user.Protocol),
			})
		}
	}
	sort.Slice(observed, func(i, j int) bool {
		if observed[i].InboundTag != observed[j].InboundTag {
			return observed[i].InboundTag < observed[j].InboundTag
		}
		return observed[i].RuntimeKey < observed[j].RuntimeKey
	})
	return observed
}

func (e *LocalExecutor) restart(ctx context.Context, command agentproto.Command,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult) agentproto.CommandResult {
	before, _ := e.controller.Status(ctx)
	if err := e.controller.Restart(ctx); err != nil {
		return result(agentproto.StateFailed, nil, "RESTART_FAILED")
	}
	status, err := e.controller.Status(ctx)
	if err != nil || !status.Running || status.PID <= 0 || (before.PID > 0 && status.PID == before.PID) {
		return result(agentproto.StateUnknown, agentproto.RestartCoreResult{
			Running: false, PID: status.PID, ObservedAtMs: e.now().UnixMilli(),
		}, "RESTART_UNCONFIRMED")
	}
	version, _ := e.version.CoreVersion(ctx)
	return result(agentproto.StateSucceeded, agentproto.RestartCoreResult{
		Running: true, PID: status.PID, Version: version, ObservedAtMs: e.now().UnixMilli(),
	}, "")
}

func (e *LocalExecutor) applyConfig(ctx context.Context, command agentproto.Command,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult) agentproto.CommandResult {
	var payload agentproto.ApplyConfigPayload
	phases := []string{"VALIDATING"}
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return result(agentproto.StateFailed, nil, "INVALID_PAYLOAD")
	}
	if agentproto.Digest(payload.Config) != payload.ConfigSHA256 {
		return result(agentproto.StateFailed, nil, "CONFIG_DIGEST_MISMATCH")
	}
	meta, err := e.loadMeta()
	if err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_META_UNAVAILABLE")
	}
	if payload.ExpectedActiveSHA256 != "" && payload.ExpectedActiveSHA256 != meta.TemplateSHA256 {
		return result(agentproto.StateFailed, nil, "ACTIVE_HASH_MISMATCH")
	}
	localized, err := e.localize(payload.Config)
	if err != nil {
		return result(agentproto.StateFailed, nil, "INVALID_CONFIG_REFERENCE")
	}
	secrets := collectSecrets(payload.Config)
	candidatePath, err := e.writeCandidate(localized)
	if err != nil {
		return result(agentproto.StateFailed, nil, "CANDIDATE_WRITE_FAILED")
	}
	defer func() { _ = os.Remove(candidatePath) }()
	validation, err := e.validator.Validate(ctx, candidatePath, secrets)
	if err != nil || !validation.Valid {
		return result(agentproto.StateFailed, agentproto.ApplyConfigResult{
			OperationID: payload.OperationID, AppliedPlan: "RESTART", Phases: append(phases, "FAILED"),
			Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
			Checks: []agentproto.CheckResult{{Name: "pinned_validation", Passed: false,
				Detail: "the pinned Xray validator rejected the candidate"}},
			ObservedAtMs: e.now().UnixMilli(),
		}, "CONFIG_VALIDATION_FAILED")
	}
	phases = append(phases, "PLANNING", "WRITING_CONFIG")
	previousActive, _ := e.readActive()
	previousMeta, _ := json.Marshal(meta)
	statusBefore, _ := e.controller.Status(ctx)
	newMeta := activeMeta{TemplateSHA256: payload.ConfigSHA256, Generation: payload.Generation,
		Inbounds: payload.Inbounds, NodeAdvertisedHost: payload.NodeAdvertisedHost}
	if err := os.Rename(candidatePath, e.activePath); err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_SWAP_FAILED")
	}
	if err := e.writeMeta(newMeta); err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_META_WRITE_FAILED")
	}
	if err := e.controller.Restart(ctx); err != nil {
		if payload.NoRollback {
			return result(agentproto.StateFailed, agentproto.ApplyConfigResult{
				OperationID: payload.OperationID, AppliedPlan: "RESTART",
				Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
				ObservedActiveSHA256: payload.ConfigSHA256, Degraded: true,
				Phases: append(phases, "RESTARTING", "FAILED"), ObservedAtMs: e.now().UnixMilli(),
			}, "RESTART_FAILED")
		}
		return e.rollback(ctx, payload, previousActive, previousMeta, result, "RESTART_FAILED")
	}
	phases = append(phases, "RESTARTING", "HEALTH_CHECKING")
	report := e.checkHealth(ctx, firstServerName(payload.Inbounds), deploymentContext(localized, payload.Inbounds, statusBefore.PID))
	if report.Healthy {
		return result(agentproto.StateSucceeded, agentproto.ApplyConfigResult{
			OperationID: payload.OperationID, AppliedPlan: "RESTART", Phases: append(phases, "VERIFYING", "SUCCEEDED"),
			Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
			ObservedActiveSHA256: payload.ConfigSHA256, Healthy: true,
			Checks: checks(report), ObservedAtMs: e.now().UnixMilli(),
		}, "")
	}
	if payload.NoRollback {
		return result(agentproto.StateFailed, agentproto.ApplyConfigResult{
			OperationID: payload.OperationID, AppliedPlan: "RESTART", Phases: append(phases, "FAILED"),
			Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
			ObservedActiveSHA256: payload.ConfigSHA256, Healthy: false, Degraded: true,
			Checks: checks(report), ObservedAtMs: e.now().UnixMilli(),
		}, "HEALTH_CHECK_FAILED")
	}
	return e.rollback(ctx, payload, previousActive, previousMeta, result, "HEALTH_CHECK_FAILED")
}

func (e *LocalExecutor) rollback(ctx context.Context, payload agentproto.ApplyConfigPayload,
	previousActive, previousMeta []byte,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult, code string) agentproto.CommandResult {
	restored := len(previousActive) > 0
	if !restored {
		// A failed first release must not leave a broken active file behind.
		_ = os.Remove(e.activePath)
		_ = os.Remove(e.metaPath)
	}
	if restored {
		if err := writeFileAtomic(e.activePath, previousActive); err != nil {
			return result(agentproto.StateUnknown, agentproto.ApplyConfigResult{
				Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
				Degraded: true, ObservedAtMs: e.now().UnixMilli(),
			}, "ROLLBACK_WRITE_FAILED")
		}
		if len(previousMeta) > 0 {
			_ = writeFileAtomic(e.metaPath, previousMeta)
		}
		_ = e.controller.Restart(ctx)
		var previousHealth health.HealthReport
		meta, _ := e.loadMeta()
		previousHealth = e.checkHealth(ctx, firstServerName(meta.Inbounds),
			deploymentContext(previousActive, meta.Inbounds, 0))
		if previousHealth.Healthy {
			return result(agentproto.StateFailed, agentproto.ApplyConfigResult{
				Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
				ObservedActiveSHA256: meta.TemplateSHA256, Healthy: false, RolledBack: true,
				Checks: checks(previousHealth), ObservedAtMs: e.now().UnixMilli(),
			}, code)
		}
	}
	return result(agentproto.StateUnknown, agentproto.ApplyConfigResult{
		Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
		Healthy: false, RolledBack: restored, Degraded: true,
		ObservedAtMs: e.now().UnixMilli(),
	}, "ROLLBACK_VERIFICATION_FAILED")
}

// checkHealth gives a freshly restarted core a bounded window to bind its
// gRPC and inbound listeners. It retries connection-level startup races only;
// process, version and certificate failures remain immediate failures.
func (e *LocalExecutor) checkHealth(ctx context.Context, serverName string, dc health.DeploymentContext) health.HealthReport {
	checker := e.healthFactory(serverName)
	report := checker.Check(ctx, dc)
	if report.Healthy || !transientAgentHealthFailure(report) {
		return report
	}
	interval := e.healthRetryInterval
	if interval <= 0 {
		interval = defaultAgentHealthRetryInterval
	}
	timeout := e.healthRetryTimeout
	if timeout <= 0 {
		timeout = defaultAgentHealthRetryTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return report
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		select {
		case <-ctx.Done():
			return report
		case <-time.After(wait):
		}
		report = checker.Check(ctx, dc)
		if report.Healthy || !transientAgentHealthFailure(report) {
			return report
		}
	}
}

func transientAgentHealthFailure(report health.HealthReport) bool {
	if len(report.Results) == 0 {
		return true
	}
	for _, check := range report.Results {
		if check.Passed {
			continue
		}
		switch check.Name {
		case "api", "stats", "runtime", "listeners":
		case "canary":
			detail := strings.ToLower(check.Detail)
			if strings.Contains(detail, "certificate") || strings.Contains(detail, "x509") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (e *LocalExecutor) reconcileUsers(ctx context.Context, command agentproto.Command,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult) agentproto.CommandResult {
	var payload agentproto.ReconcileUsersPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return result(agentproto.StateFailed, nil, "INVALID_PAYLOAD")
	}
	if agentproto.Digest(payload.Config) != payload.ConfigSHA256 {
		return result(agentproto.StateFailed, nil, "CONFIG_DIGEST_MISMATCH")
	}
	meta, err := e.loadMeta()
	if err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_META_UNAVAILABLE")
	}
	if !sameInboundTopology(meta.Inbounds, payload.Inbounds) {
		return result(agentproto.StateFailed, nil, "CONFIG_REQUIRES_RESTART")
	}
	localized, err := e.localize(payload.Config)
	if err != nil {
		return result(agentproto.StateFailed, nil, "INVALID_CONFIG_REFERENCE")
	}
	candidatePath, err := e.writeCandidate(localized)
	if err != nil {
		return result(agentproto.StateFailed, nil, "CANDIDATE_WRITE_FAILED")
	}
	defer func() { _ = os.Remove(candidatePath) }()
	validation, err := e.validator.Validate(ctx, candidatePath, collectSecrets(payload.Config))
	if err != nil || !validation.Valid {
		return result(agentproto.StateFailed, nil, "CONFIG_VALIDATION_FAILED")
	}
	// Write the recovery configuration before any dynamic runtime mutation:
	// a core restart must never resurrect a removed credential.
	if err := os.Rename(candidatePath, e.activePath); err != nil {
		return result(agentproto.StateFailed, nil, "CHECKPOINT_FAILED")
	}
	newMeta := activeMeta{TemplateSHA256: payload.ConfigSHA256, Generation: payload.Generation,
		Inbounds: payload.Inbounds, NodeAdvertisedHost: payload.NodeAdvertisedHost}
	if err := e.writeMeta(newMeta); err != nil {
		return result(agentproto.StateFailed, nil, "CHECKPOINT_FAILED")
	}
	desired := map[string]bool{}
	for _, spec := range payload.Users {
		if spec.Present {
			desired[spec.InboundTag+"\x00"+spec.RuntimeKey] = true
		}
	}
	observedByInbound := map[string][]core.RuntimeUser{}
	for _, spec := range payload.Inbounds {
		if !spec.Enabled {
			continue
		}
		runtimeUsers, err := e.users.ListRuntimeUsers(ctx, spec.Tag)
		if err != nil {
			return result(agentproto.StateUnknown, nil, "RUNTIME_UNAVAILABLE")
		}
		current := map[string]core.RuntimeUser{}
		for _, user := range runtimeUsers {
			current[user.RuntimeKey] = user
		}
		for _, desiredUser := range payload.Users {
			if desiredUser.InboundTag != spec.Tag {
				continue
			}
			_, present := current[desiredUser.RuntimeKey]
			switch {
			case desiredUser.Present && desiredUser.Replace && present:
				if err := e.users.RemoveRuntimeUser(ctx, spec.Tag, desiredUser.RuntimeKey); err != nil {
					return result(agentproto.StateUnknown, nil, "RUNTIME_MUTATION_FAILED")
				}
				fallthrough
			case desiredUser.Present && (!present || desiredUser.Replace):
				if err := e.users.AddRuntimeUser(ctx, spec.Tag, core.RuntimeUser{
					RuntimeKey: desiredUser.RuntimeKey,
					Protocol:   core.Protocol(desiredUser.Protocol),
					Level:      0,
					Credential: core.CredentialMaterial{
						Protocol: core.Protocol(desiredUser.Protocol), Secret: desiredUser.Secret,
					},
				}); err != nil {
					return result(agentproto.StateUnknown, nil, "RUNTIME_MUTATION_FAILED")
				}
			case !desiredUser.Present && present:
				if err := e.users.RemoveRuntimeUser(ctx, spec.Tag, desiredUser.RuntimeKey); err != nil {
					return result(agentproto.StateUnknown, nil, "RUNTIME_MUTATION_FAILED")
				}
			}
		}
		// Remove nd: runtime users that are no longer desired. External
		// (non-nd:) users are never touched.
		for key := range current {
			if !strings.HasPrefix(key, "nd:") {
				continue
			}
			if desired[spec.Tag+"\x00"+key] {
				continue
			}
			if err := e.users.RemoveRuntimeUser(ctx, spec.Tag, key); err != nil {
				return result(agentproto.StateUnknown, nil, "RUNTIME_MUTATION_FAILED")
			}
		}
		after, err := e.users.ListRuntimeUsers(ctx, spec.Tag)
		if err != nil {
			return result(agentproto.StateUnknown, nil, "RUNTIME_VERIFY_FAILED")
		}
		observedByInbound[spec.Tag] = after
	}
	var observed []agentproto.ObservedUser
	actual := map[string]bool{}
	for tag, users := range observedByInbound {
		for _, user := range users {
			if !strings.HasPrefix(user.RuntimeKey, "nd:") {
				continue
			}
			observed = append(observed, agentproto.ObservedUser{
				InboundTag: tag, RuntimeKey: user.RuntimeKey, Protocol: string(user.Protocol),
			})
			actual[tag+"\x00"+user.RuntimeKey] = true
		}
	}
	verified := len(actual) == len(desired)
	for key := range desired {
		if !actual[key] {
			verified = false
		}
	}
	sort.Slice(observed, func(i, j int) bool {
		if observed[i].InboundTag != observed[j].InboundTag {
			return observed[i].InboundTag < observed[j].InboundTag
		}
		return observed[i].RuntimeKey < observed[j].RuntimeKey
	})
	state := agentproto.StateSucceeded
	code := ""
	if !verified {
		state = agentproto.StateFailed
		code = "RUNTIME_VERIFICATION_FAILED"
	}
	return result(state, agentproto.ReconcileUsersResult{
		Generation: payload.Generation, ConfigSHA256: payload.ConfigSHA256,
		Verified: verified, ObservedUsers: observed, ObservedAtMs: e.now().UnixMilli(),
	}, code)
}

func (e *LocalExecutor) diagnostic(ctx context.Context, command agentproto.Command,
	result func(agentproto.CommandState, any, string) agentproto.CommandResult) agentproto.CommandResult {
	var payload agentproto.RunDiagnosticPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return result(agentproto.StateFailed, nil, "INVALID_PAYLOAD")
	}
	meta, err := e.loadMeta()
	if err != nil {
		return result(agentproto.StateFailed, nil, "ACTIVE_META_UNAVAILABLE")
	}
	check, code := e.runDiagnostic(ctx, meta, payload)
	state := agentproto.StateSucceeded
	if !check.OK {
		state = agentproto.StateFailed
	}
	return result(state, agentproto.RunDiagnosticResult{
		Kind: payload.Kind, State: string(state), Results: []agentproto.DiagnosticCheck{check},
		FinishedAtMs: e.now().UnixMilli(),
	}, code)
}

func (e *LocalExecutor) runDiagnostic(ctx context.Context, meta activeMeta,
	payload agentproto.RunDiagnosticPayload) (agentproto.DiagnosticCheck, string) {
	check := agentproto.DiagnosticCheck{Name: payload.Kind}
	start := time.Now()
	finish := func(ok bool, code, detail string) (agentproto.DiagnosticCheck, string) {
		check.OK = ok
		check.Code = code
		check.Detail = detail
		check.DurationMs = time.Since(start).Milliseconds()
		return check, code
	}
	var spec *agentproto.InboundSpec
	for index := range meta.Inbounds {
		if meta.Inbounds[index].InboundID == payload.InboundID {
			spec = &meta.Inbounds[index]
			break
		}
	}
	switch payload.Kind {
	case "DNS_RESOLVE":
		if meta.NodeAdvertisedHost == "" {
			return finish(false, "TARGET_UNAVAILABLE", "no advertised host")
		}
		addresses, err := net.DefaultResolver.LookupHost(ctx, meta.NodeAdvertisedHost)
		if err != nil {
			return finish(false, "DNS_FAILED", "the published host could not be resolved")
		}
		if len(addresses) > 4 {
			addresses = addresses[:4]
		}
		return finish(true, "", "resolved: "+strings.Join(addresses, ", "))
	case "XRAY_API_PROBE":
		if _, err := e.stats.ReadUserCounters(ctx); err != nil {
			return finish(false, "API_UNAVAILABLE", "the fixed loopback Xray API is unavailable")
		}
		return finish(true, "", "the fixed loopback Xray API is reachable")
	case "TCP_CONNECT", "TLS_HANDSHAKE":
		if spec == nil || spec.AdvertisedPort == 0 || !spec.Enabled {
			return finish(false, "TARGET_UNAVAILABLE", "the inbound has no published endpoint")
		}
		address := net.JoinHostPort(meta.NodeAdvertisedHost, fmt.Sprint(spec.AdvertisedPort))
		if payload.Kind == "TCP_CONNECT" {
			conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
			if err != nil {
				return finish(false, "CONNECT_FAILED", "the published endpoint is not reachable")
			}
			_ = conn.Close()
			return finish(true, "", "connected to the published endpoint")
		}
		return e.tlsDiagnostic(ctx, start, meta.NodeAdvertisedHost, spec.AdvertisedPort, spec, false)
	case "PROTOCOL_CANARY":
		if spec == nil || !spec.Enabled || spec.ListenPort == 0 {
			return finish(false, "TARGET_UNAVAILABLE", "the local listener is unavailable")
		}
		host := spec.ListenAddress
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		return e.tlsDiagnostic(ctx, start, host, spec.ListenPort, spec, true)
	default:
		return finish(false, "UNSUPPORTED", "the diagnostic kind is not supported")
	}
}

func (e *LocalExecutor) tlsDiagnostic(ctx context.Context, start time.Time, host string, port uint32,
	spec *agentproto.InboundSpec, canary bool) (agentproto.DiagnosticCheck, string) {
	check := agentproto.DiagnosticCheck{Name: "TLS_HANDSHAKE"}
	if canary {
		check.Name = "PROTOCOL_CANARY"
	}
	serverName := spec.ServerName
	if serverName == "" {
		serverName = host
	}
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{
		ServerName: serverName, MinVersion: tls.VersionTLS12,
		NextProtos: append([]string(nil), spec.ALPN...),
	}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	finish := func(ok bool, code, detail string) (agentproto.DiagnosticCheck, string) {
		check.OK = ok
		check.Code = code
		check.Detail = detail
		check.DurationMs = time.Since(start).Milliseconds()
		return check, code
	}
	if err != nil {
		return finish(false, "TLS_FAILED", "the TLS handshake failed")
	}
	state := conn.(*tls.Conn).ConnectionState()
	_ = conn.Close()
	if len(spec.ALPN) > 0 && state.NegotiatedProtocol == "" {
		return finish(false, "ALPN_MISMATCH", "no configured ALPN protocol was negotiated")
	}
	detail := fmt.Sprintf("TLS %s", tlsVersionName(state.Version))
	if canary {
		detail += "; credential-level authentication was not performed"
	}
	return finish(true, "", detail)
}

func (e *LocalExecutor) localize(template []byte) ([]byte, error) {
	var document map[string]any
	if err := json.Unmarshal(template, &document); err != nil {
		return nil, err
	}
	inbounds, ok := document["inbounds"].([]any)
	if !ok || len(inbounds) == 0 {
		return nil, errors.New("no inbounds")
	}
	apiFound := false
	for _, entry := range inbounds {
		inboundMap, ok := entry.(map[string]any)
		if !ok {
			return nil, errors.New("invalid inbound")
		}
		tag, _ := inboundMap["tag"].(string)
		if tag == "api" {
			if listen, _ := inboundMap["listen"].(string); listen != "127.0.0.1" {
				return nil, errors.New("management API must bind loopback")
			}
			port, _ := inboundMap["port"].(float64)
			if int(port) != 10085 {
				return nil, errors.New("management API port is not fixed")
			}
			apiFound = true
		}
		stream, ok := inboundMap["streamSettings"].(map[string]any)
		if !ok {
			continue
		}
		tlsSettings, ok := stream["tlsSettings"].(map[string]any)
		if !ok {
			continue
		}
		certificates, ok := tlsSettings["certificates"].([]any)
		if !ok {
			continue
		}
		for _, item := range certificates {
			certificate, ok := item.(map[string]any)
			if !ok {
				return nil, errors.New("invalid certificate entry")
			}
			certRef, _ := certificate["certificateFile"].(string)
			keyRef, _ := certificate["keyFile"].(string)
			serverName, _ := tlsSettings["serverName"].(string)
			var alpn []string
			if values, ok := tlsSettings["alpn"].([]any); ok {
				for _, value := range values {
					if item, ok := value.(string); ok {
						alpn = append(alpn, item)
					}
				}
			}
			resolved, err := e.tls.Resolve(inbound.TLSRef{
				CertificateRef: certRef, KeyRef: keyRef, ServerName: serverName, ALPN: alpn,
			})
			if err != nil {
				return nil, err
			}
			certificate["certificateFile"] = resolved.CertificateFile
			certificate["keyFile"] = resolved.KeyFile
		}
	}
	if !apiFound {
		return nil, errors.New("management API inbound is missing")
	}
	return json.MarshalIndent(document, "", "  ")
}

func (e *LocalExecutor) writeCandidate(content []byte) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(e.activePath), ".candidate-*.json")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return "", err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	return name, nil
}

func collectSecrets(template []byte) []string {
	var document struct {
		Inbounds []struct {
			Settings struct {
				Clients []struct {
					Password string `json:"password"`
					ID       string `json:"id"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(template, &document); err != nil {
		return nil
	}
	var secrets []string
	for _, inbound := range document.Inbounds {
		for _, client := range inbound.Settings.Clients {
			if client.Password != "" {
				secrets = append(secrets, client.Password)
			}
			if client.ID != "" {
				secrets = append(secrets, client.ID)
			}
		}
	}
	return secrets
}

func firstServerName(inbounds []agentproto.InboundSpec) string {
	for _, spec := range inbounds {
		if spec.ServerName != "" {
			return spec.ServerName
		}
	}
	return ""
}

func sameInboundTopology(first, second []agentproto.InboundSpec) bool {
	if len(first) != len(second) {
		return false
	}
	byID := map[string]agentproto.InboundSpec{}
	for _, spec := range first {
		byID[spec.InboundID] = spec
	}
	for _, spec := range second {
		existing, ok := byID[spec.InboundID]
		if !ok || existing.Tag != spec.Tag || existing.ListenAddress != spec.ListenAddress ||
			existing.ListenPort != spec.ListenPort || existing.Enabled != spec.Enabled ||
			existing.Protocol != spec.Protocol {
			return false
		}
	}
	return true
}

func deploymentContext(content []byte, inbounds []agentproto.InboundSpec, previousPID int) health.DeploymentContext {
	context := health.DeploymentContext{PreviousPID: previousPID}
	var document struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Listen   string `json:"listen"`
			Port     uint32 `json:"port"`
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	_ = json.Unmarshal(content, &document)
	metaByTag := map[string]agentproto.InboundSpec{}
	for _, spec := range inbounds {
		metaByTag[spec.Tag] = spec
		if spec.ServerName != "" && context.ServerName == "" {
			context.ServerName = spec.ServerName
		}
	}
	for _, inbound := range document.Inbounds {
		if inbound.Tag == "api" {
			continue
		}
		expectation := health.InboundExpectation{
			Tag: inbound.Tag,
			Listeners: []health.ListenerExpectation{{
				Address: inbound.Listen, Port: inbound.Port,
			}},
		}
		for _, client := range inbound.Settings.Clients {
			if client.Email != "" {
				expectation.RuntimeKeys = append(expectation.RuntimeKeys, client.Email)
			}
		}
		context.Inbounds = append(context.Inbounds, expectation)
	}
	return context
}

func tlsVersionName(version uint16) string {
	switch version {
	case tls.VersionTLS13:
		return "1.3"
	case tls.VersionTLS12:
		return "1.2"
	case tls.VersionTLS11:
		return "1.1"
	case tls.VersionTLS10:
		return "1.0"
	default:
		return fmt.Sprintf("0x%04x", version)
	}
}

func checks(report health.HealthReport) []agentproto.CheckResult {
	out := make([]agentproto.CheckResult, 0, len(report.Results))
	for _, result := range report.Results {
		out = append(out, agentproto.CheckResult{
			Name: result.Name, Passed: result.Passed, Detail: result.Detail,
			DurationMs: result.Duration.Milliseconds(),
		})
	}
	return out
}
