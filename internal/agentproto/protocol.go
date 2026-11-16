// Package agentproto contains the versioned, closed Control/Agent wire
// contract. It has no database, systemd, HTTP-server or command-execution
// dependencies. Every request carries node identity and every command carries
// a ULID, schema version, generation, fencing token, deadline and canonical
// payload digest.
package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// SchemaVersion is the only accepted command/result payload schema.
const SchemaVersion = 1

// MaxPayloadBytes bounds one command payload.
const MaxPayloadBytes = 1 << 20

// MaxTrafficBatchBytes bounds one traffic upload.
const MaxTrafficBatchBytes = 2 << 20

// MaxTrafficBatches bounds one upload request.
const MaxTrafficBatches = 100

// NodeURI builds the certificate URI SAN that binds a client certificate to a
// node ID.
func NodeURI(nodeID string) string { return "netdock://node/" + nodeID }

// CommandType is the closed command set.
type CommandType string

const (
	CommandObserveStatus  CommandType = "OBSERVE_STATUS"
	CommandReconcileUsers CommandType = "RECONCILE_USERS"
	CommandApplyConfig    CommandType = "APPLY_CONFIG"
	CommandRestartCore    CommandType = "RESTART_CORE"
	CommandRunDiagnostic  CommandType = "RUN_DIAGNOSTIC"
	CommandCollectTraffic CommandType = "COLLECT_TRAFFIC"
)

// ValidCommandType reports whether the value belongs to the closed set.
func ValidCommandType(value CommandType) bool {
	switch value {
	case CommandObserveStatus, CommandReconcileUsers, CommandApplyConfig,
		CommandRestartCore, CommandRunDiagnostic, CommandCollectTraffic:
		return true
	}
	return false
}

// CommandState is the persisted command lifecycle.
type CommandState string

const (
	StatePending    CommandState = "PENDING"
	StateLeased     CommandState = "LEASED"
	StateRunning    CommandState = "RUNNING"
	StateSucceeded  CommandState = "SUCCEEDED"
	StateFailed     CommandState = "FAILED"
	StateUnknown    CommandState = "UNKNOWN"
	StateSuperseded CommandState = "SUPERSEDED"
)

// Terminal reports whether a state is final.
func (s CommandState) Terminal() bool {
	switch s {
	case StateSucceeded, StateFailed, StateUnknown, StateSuperseded:
		return true
	}
	return false
}

// ValidState reports whether a persisted state is known.
func ValidState(value CommandState) bool {
	switch value {
	case StatePending, StateLeased, StateRunning, StateSucceeded, StateFailed,
		StateUnknown, StateSuperseded:
		return true
	}
	return false
}

// Capabilities declares the fixed local abilities of an Agent.
type Capabilities struct {
	CoreType     string        `json:"core_type"`
	Protocols    []string      `json:"protocols"`
	CommandTypes []CommandType `json:"command_types"`
	Traffic      bool          `json:"traffic"`
	TLSVersion   string        `json:"tls_version"`
}

// HostSnapshot is optional point-in-time host telemetry attached to a poll.
// Rates describe non-loopback interfaces and resource values contain no host
// identifiers or interface names.
type HostSnapshot struct {
	Available         bool    `json:"available"`
	ObservedAtMs      int64   `json:"observed_at_ms"`
	CPUUsagePercent   float64 `json:"cpu_usage_percent"`
	MemoryUsedBytes   uint64  `json:"memory_used_bytes"`
	MemoryTotalBytes  uint64  `json:"memory_total_bytes"`
	StorageUsedBytes  uint64  `json:"storage_used_bytes"`
	StorageTotalBytes uint64  `json:"storage_total_bytes"`
	NetworkUpBps      uint64  `json:"network_up_bps"`
	NetworkDownBps    uint64  `json:"network_down_bps"`
}

// PollRequest is the Agent heartbeat/claim request. LastResult is the durable
// result of the previously leased command, if any.
type PollRequest struct {
	NodeID           string         `json:"node_id"`
	AgentVersion     string         `json:"agent_version"`
	Capabilities     Capabilities   `json:"capabilities"`
	LastResult       *CommandResult `json:"last_result,omitempty"`
	LastFencingToken int64          `json:"last_fencing_token"`
	TrafficBacklog   int            `json:"traffic_backlog"`
	Host             *HostSnapshot  `json:"host,omitempty"`
}

// Command is the leased unit of work. Payload must be hashed byte-for-byte
// before decoding.
type Command struct {
	ID                   string          `json:"id"`
	NodeID               string          `json:"node_id"`
	Type                 CommandType     `json:"type"`
	PayloadSchemaVersion int             `json:"payload_schema_version"`
	Generation           int64           `json:"generation"`
	FencingToken         int64           `json:"fencing_token"`
	DeadlineMs           int64           `json:"deadline_ms"`
	Payload              json.RawMessage `json:"payload"`
	PayloadSHA256        string          `json:"payload_sha256"`
}

// PollResponse returns at most one command.
type PollResponse struct {
	Command          *Command `json:"command,omitempty"`
	ServerTimeMs     int64    `json:"server_time_ms"`
	ResultAcceptedID string   `json:"result_accepted_id,omitempty"`
}

// CommandResult is the Agent's authoritative command outcome.
type CommandResult struct {
	CommandID    string          `json:"command_id"`
	NodeID       string          `json:"node_id"`
	State        CommandState    `json:"state"`
	Result       json.RawMessage `json:"result,omitempty"`
	ResultSHA256 string          `json:"result_sha256,omitempty"`
	ErrorCode    string          `json:"error_code,omitempty"`
}

// Validate checks a result envelope.
func (r *CommandResult) Validate() error {
	if r == nil {
		return nil
	}
	if r.CommandID == "" || r.NodeID == "" {
		return errors.New("agentproto: result identity is incomplete")
	}
	switch r.State {
	case StateSucceeded, StateFailed, StateUnknown:
	default:
		return errors.New("agentproto: result state is not terminal")
	}
	if len(r.Result) > MaxPayloadBytes {
		return errors.New("agentproto: result is too large")
	}
	if len(r.Result) > 0 && r.ResultSHA256 != Digest(r.Result) {
		return errors.New("agentproto: result digest mismatch")
	}
	return nil
}

// Digest returns the lowercase hex SHA-256 of payload.
func Digest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// EmptyPayload is the canonical empty object used by commands without input.
var EmptyPayload = json.RawMessage(`{}`)

// ValidatePayload bounds and validates a JSON object payload.
func ValidatePayload(payload json.RawMessage) error {
	if len(payload) == 0 || len(payload) > MaxPayloadBytes {
		return fmt.Errorf("agentproto: payload size is invalid")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil {
		return fmt.Errorf("agentproto: payload is not a JSON object: %w", err)
	}
	return nil
}

// ObserveStatusPayload has no fields.
type ObserveStatusPayload struct{}

// UserSpec is one desired runtime user. Secret exists only in the encrypted
// command payload and in Agent memory.
type UserSpec struct {
	InboundTag string `json:"inbound_tag"`
	RuntimeKey string `json:"runtime_key"`
	Protocol   string `json:"protocol"`
	Secret     string `json:"secret"`
	Present    bool   `json:"present"`
	// Replace asks the Agent to remove and re-add an existing runtime key
	// because its secret changed. Without it a present key is left alone.
	Replace bool `json:"replace,omitempty"`
}

// InboundSpec is the controlled node-local metadata of one inbound. It is
// used for recovery rendering and fixed diagnostics; it never carries TLS
// private material.
type InboundSpec struct {
	InboundID      string   `json:"inbound_id"`
	Tag            string   `json:"tag"`
	Protocol       string   `json:"protocol"`
	ListenAddress  string   `json:"listen_address"`
	ListenPort     uint32   `json:"listen_port"`
	AdvertisedHost string   `json:"advertised_host,omitempty"`
	AdvertisedPort uint32   `json:"advertised_port,omitempty"`
	ServerName     string   `json:"server_name,omitempty"`
	ALPN           []string `json:"alpn,omitempty"`
	Enabled        bool     `json:"enabled"`
}

// ReconcileUsersPayload carries a complete desired user set. Control computes
// the set; the Agent applies the diff and reports an authoritative post
// observation.
type ReconcileUsersPayload struct {
	Generation         int64           `json:"generation"`
	ConfigSHA256       string          `json:"config_sha256"`
	Config             json.RawMessage `json:"config"`
	Users              []UserSpec      `json:"users"`
	Inbounds           []InboundSpec   `json:"inbounds,omitempty"`
	NodeAdvertisedHost string          `json:"node_advertised_host,omitempty"`
	Observe            bool            `json:"observe"`
}

// ApplyConfigPayload carries a rendered, node-independent configuration.
type ApplyConfigPayload struct {
	OperationID          string          `json:"operation_id,omitempty"`
	ProposedPlan         string          `json:"proposed_plan,omitempty"`
	NoRollback           bool            `json:"no_rollback,omitempty"`
	Generation           int64           `json:"generation"`
	ConfigSHA256         string          `json:"config_sha256"`
	Config               json.RawMessage `json:"config"`
	ExpectedActiveSHA256 string          `json:"expected_active_sha256"`
	Reason               string          `json:"reason"`
	Inbounds             []InboundSpec   `json:"inbounds,omitempty"`
	NodeAdvertisedHost   string          `json:"node_advertised_host,omitempty"`
}

// RestartCorePayload requests a fixed controlled restart.
type RestartCorePayload struct {
	Reason string `json:"reason"`
}

// RunDiagnosticPayload carries only fixed target identifiers.
type RunDiagnosticPayload struct {
	Kind      string `json:"kind"`
	NodeID    string `json:"node_id"`
	InboundID string `json:"inbound_id"`
}

// CollectTrafficPayload requests one immediate local sample.
type CollectTrafficPayload struct{}

// ObservedUser is the presence/credential-redacted runtime observation.
type ObservedUser struct {
	InboundTag string `json:"inbound_tag"`
	RuntimeKey string `json:"runtime_key"`
	Protocol   string `json:"protocol"`
}

// ObserveStatusResult is the authoritative status observation.
type ObserveStatusResult struct {
	CoreObserved       bool           `json:"core_observed"`
	CoreRunning        bool           `json:"core_running"`
	PID                int            `json:"pid"`
	Version            string         `json:"version"`
	VersionVerified    bool           `json:"version_verified"`
	ActiveConfigSHA256 string         `json:"active_config_sha256"`
	ObservedUsers      []ObservedUser `json:"observed_users"`
	ObservedAtMs       int64          `json:"observed_at_ms"`
}

// ReconcileUsersResult reports the post-mutation observation.
type ReconcileUsersResult struct {
	Generation    int64          `json:"generation"`
	ConfigSHA256  string         `json:"config_sha256"`
	Verified      bool           `json:"verified"`
	ObservedUsers []ObservedUser `json:"observed_users"`
	Warnings      []string       `json:"warnings,omitempty"`
	ObservedAtMs  int64          `json:"observed_at_ms"`
}

// CheckResult is one normalized Agent-side health layer.
type CheckResult struct {
	Name       string `json:"name"`
	Passed     bool   `json:"passed"`
	Detail     string `json:"detail,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// ApplyConfigResult is the transactional apply/rollback report.
type ApplyConfigResult struct {
	OperationID          string        `json:"operation_id,omitempty"`
	AppliedPlan          string        `json:"applied_plan,omitempty"`
	Phases               []string      `json:"phases,omitempty"`
	Generation           int64         `json:"generation"`
	ConfigSHA256         string        `json:"config_sha256"`
	ObservedActiveSHA256 string        `json:"observed_active_sha256"`
	Healthy              bool          `json:"healthy"`
	RolledBack           bool          `json:"rolled_back"`
	Degraded             bool          `json:"degraded"`
	Checks               []CheckResult `json:"checks"`
	ObservedAtMs         int64         `json:"observed_at_ms"`
}

// RestartCoreResult is a post-restart observation.
type RestartCoreResult struct {
	Running      bool   `json:"running"`
	PID          int    `json:"pid"`
	Version      string `json:"version"`
	ObservedAtMs int64  `json:"observed_at_ms"`
}

// DiagnosticCheck is one normalized diagnostic layer.
type DiagnosticCheck struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	DurationMs int64  `json:"duration_ms"`
	Code       string `json:"code,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// RunDiagnosticResult is the Agent diagnostic report.
type RunDiagnosticResult struct {
	Kind         string            `json:"kind"`
	State        string            `json:"state"`
	Results      []DiagnosticCheck `json:"results"`
	FinishedAtMs int64             `json:"finished_at_ms"`
}

// CollectTrafficResult reports one local sample.
type CollectTrafficResult struct {
	Sampled     bool   `json:"sampled"`
	EpochID     string `json:"epoch_id"`
	Sequence    int64  `json:"sequence"`
	Backlog     int    `json:"backlog"`
	SampledAtMs int64  `json:"sampled_at_ms"`
}

// ProcessIdentity is the restart-stable local core identity.
type ProcessIdentity struct {
	PID              int    `json:"pid"`
	BootID           string `json:"boot_id"`
	StartTicks       uint64 `json:"start_ticks"`
	ProcessStartedMs int64  `json:"process_started_ms"`
	UptimeSeconds    uint32 `json:"uptime_seconds"`
}

// Counter is one cumulative runtime-key counter.
type Counter struct {
	RuntimeKey string `json:"runtime_key"`
	Uplink     int64  `json:"uplink"`
	Downlink   int64  `json:"downlink"`
}

// TrafficGapMarker is an Agent-detected interval that cannot be counted.
type TrafficGapMarker struct {
	Reason      string `json:"reason"`
	StartedAtMs int64  `json:"started_at_ms"`
	EndedAtMs   int64  `json:"ended_at_ms"`
	RuntimeKey  string `json:"runtime_key,omitempty"`
}

// TrafficBatch is one idempotent (node, epoch, sequence) upload.
type TrafficBatch struct {
	NodeID       string            `json:"node_id"`
	AgentEpochID string            `json:"agent_epoch_id"`
	Sequence     int64             `json:"sequence"`
	SampledAtMs  int64             `json:"sampled_at_ms"`
	Identity     ProcessIdentity   `json:"identity"`
	Counters     []Counter         `json:"counters"`
	Gap          *TrafficGapMarker `json:"gap,omitempty"`
	SHA256       string            `json:"sha256"`
}

// TrafficBatchDigest computes the canonical digest of a batch excluding the
// SHA256 field.
func TrafficBatchDigest(batch TrafficBatch) string {
	copy := batch
	copy.SHA256 = ""
	encoded, _ := json.Marshal(copy)
	return Digest(encoded)
}

// TrafficUploadRequest uploads a bounded, ordered batch set.
type TrafficUploadRequest struct {
	NodeID  string         `json:"node_id"`
	Batches []TrafficBatch `json:"batches"`
}

// TrafficAck acknowledges applied sequences.
type TrafficAck struct {
	AgentEpochID string `json:"agent_epoch_id"`
	Sequence     int64  `json:"sequence"`
}

// TrafficUploadResponse returns the durable acknowledgements.
type TrafficUploadResponse struct {
	Acks []TrafficAck `json:"acks"`
}

// EnrollRequest is the one-time enrollment request.
type EnrollRequest struct {
	NodeID string `json:"node_id"`
	Token  string `json:"token"`
	CSR    string `json:"csr_pem"`
}

// CertificateBundle is the issued client identity.
type CertificateBundle struct {
	CertificatePEM string `json:"certificate_pem"`
	CAPEM          string `json:"ca_pem"`
	Serial         string `json:"serial"`
	NotAfterMs     int64  `json:"not_after_ms"`
	NodeID         string `json:"node_id"`
}

// RenewRequest rotates a client certificate over the existing mTLS channel.
type RenewRequest struct {
	CSR string `json:"csr_pem"`
}

// AgentError is the stable error envelope of the Agent listener.
type AgentError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrorEnvelope wraps an Agent error.
type ErrorEnvelope struct {
	Error AgentError `json:"error"`
}
