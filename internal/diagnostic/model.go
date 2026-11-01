// Package diagnostic implements the fixed, bounded network diagnostics of
// Phase 3D. Targets are resolved exclusively from controlled node/inbound
// rows; a request can never supply a hostname, port, URL, path or command.
package diagnostic

import (
	"errors"
	"time"
)

// Kind is a fixed diagnostic action.
type Kind string

const (
	// KindDNSResolve resolves the operator-published node host.
	KindDNSResolve Kind = "DNS_RESOLVE"
	// KindTCPConnect connects to the operator-published inbound endpoint.
	KindTCPConnect Kind = "TCP_CONNECT"
	// KindTLSHandshake completes a verified TLS handshake with the published
	// endpoint and certificate name.
	KindTLSHandshake Kind = "TLS_HANDSHAKE"
	// KindXrayAPIProbe reaches the fixed loopback Xray management API.
	KindXrayAPIProbe Kind = "XRAY_API_PROBE"
	// KindProtocolCanary performs a local TLS/ALPN handshake against the
	// controlled listener. It does not authenticate a proxy credential.
	KindProtocolCanary Kind = "PROTOCOL_CANARY"
)

// ParseKind validates a kind.
func ParseKind(value string) (Kind, error) {
	switch Kind(value) {
	case KindDNSResolve, KindTCPConnect, KindTLSHandshake, KindXrayAPIProbe, KindProtocolCanary:
		return Kind(value), nil
	default:
		return "", ErrInvalidKind
	}
}

// RunState is the terminal state of a diagnostic run.
type RunState string

const (
	RunSucceeded RunState = "SUCCEEDED"
	RunFailed    RunState = "FAILED"
	RunTimedOut  RunState = "TIMEOUT"
	RunDenied    RunState = "DENIED"
)

// CheckResult is one normalized, credential-free result.
type CheckResult struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	DurationMs int64  `json:"duration_ms"`
	Code       string `json:"code,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// Run is one persisted diagnostic execution.
type Run struct {
	ID           string
	ActorAdminID string
	NodeID       string
	InboundID    string
	Kind         Kind
	State        RunState
	StartedAtMs  int64
	FinishedAtMs int64
	Results      []CheckResult
	ErrorCode    string
}

// Target is one node/inbound pair an administrator may diagnose.
type Target struct {
	NodeID         string  `json:"node_id"`
	NodeName       string  `json:"node_name"`
	AdvertisedHost string  `json:"advertised_host,omitempty"`
	InboundID      string  `json:"inbound_id,omitempty"`
	InboundTag     string  `json:"inbound_tag,omitempty"`
	Protocol       string  `json:"protocol,omitempty"`
	Enabled        bool    `json:"enabled,omitempty"`
	AdvertisedPort *uint32 `json:"advertised_port,omitempty"`
	ServerName     string  `json:"server_name,omitempty"`
}

// Error classes.
var (
	// ErrInvalidKind marks an unknown diagnostic action.
	ErrInvalidKind = errors.New("diagnostic: kind is invalid")
	// ErrTargetUnavailable marks an action whose controlled target is missing.
	ErrTargetUnavailable = errors.New("diagnostic: target is unavailable")
	// ErrBusy marks a concurrency limit rejection.
	ErrBusy = errors.New("diagnostic: too many concurrent diagnostics")
	// ErrInvalidTarget marks an inbound that does not belong to the node or a
	// missing required target.
	ErrInvalidTarget = errors.New("diagnostic: target is invalid")
)

// DefaultTimeout bounds one diagnostic run.
const DefaultTimeout = 10 * time.Second

// DefaultConcurrency bounds simultaneous runs.
const DefaultConcurrency = 4
