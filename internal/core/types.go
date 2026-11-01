// Package core defines the kernel-independent contracts that NetDock uses to
// talk to a proxy core.
//
// The package deliberately contains no protobuf types: every value object
// here is expressed in plain Go, and the conversion to and from a concrete
// core's wire format happens inside the adapter (see internal/core/xray).
package core

import "time"

// Protocol is a proxy protocol that NetDock manages.
type Protocol string

const (
	// ProtocolUnknown marks a runtime user whose protocol could not be
	// determined. It is never a valid target for a mutation.
	ProtocolUnknown Protocol = "UNKNOWN"
	// ProtocolTrojan is the Trojan protocol.
	ProtocolTrojan Protocol = "TROJAN"
	// ProtocolVLESS is the VLESS protocol.
	ProtocolVLESS Protocol = "VLESS"
)

// Direction is the traffic direction of a counter.
type Direction string

const (
	// DirectionUplink is the traffic from the client to the server.
	DirectionUplink Direction = "UPLINK"
	// DirectionDownlink is the traffic from the server to the client.
	DirectionDownlink Direction = "DOWNLINK"
)

// CoreIdentity describes the core instance an adapter is talking to.
type CoreIdentity struct {
	// Kind is the core implementation, for example "xray".
	Kind string
	// Version is the core version the adapter is allowed to work with.
	Version string
	// APIAddress is the endpoint the adapter talks to.
	APIAddress string
}

// MutationPersistenceExternalCheckpoint is the persistence mode of a dynamic
// user mutation: the core keeps the user in memory only, so NetDock has to
// write a recovery checkpoint before the mutation is applied.
const MutationPersistenceExternalCheckpoint = "EXTERNAL_CHECKPOINT_REQUIRED"

// MutationCapability describes whether a protocol supports dynamic user
// mutation through the core API.
type MutationCapability struct {
	// Supported reports whether the protocol can be mutated at runtime.
	Supported bool
	// PreservesExistingStreams reports whether the mutation keeps the
	// connections that are already established.
	PreservesExistingStreams bool
	// Persistence names the persistence model of the mutation.
	Persistence string
}

// TrafficCapability describes whether user traffic counters can be read.
type TrafficCapability struct {
	// Supported reports whether traffic counters can be read.
	Supported bool
	// Granularity names the level the counters are reported at.
	Granularity string
	// Cumulative reports whether the counters are cumulative since the core
	// started, rather than per sampling interval.
	Cumulative bool
}

// ApplyCapability describes whether a full configuration can be applied.
type ApplyCapability struct {
	// Supported reports whether full configuration apply is available.
	Supported bool
	// Atomic reports whether the apply is atomic.
	Atomic bool
}

// ConnectionCapability describes how connections are affected by core
// operations.
type ConnectionCapability struct {
	// SelectiveDisconnect reports whether a single user can be disconnected.
	SelectiveDisconnect bool
	// DropAllOnRestart reports whether a core restart drops every
	// connection on the node.
	DropAllOnRestart bool
}

// CapabilitySet is the capability declaration of a core adapter.
type CapabilitySet struct {
	// DynamicUsers maps a protocol to its dynamic mutation capability.
	DynamicUsers map[Protocol]MutationCapability
	// UserTraffic describes the user traffic counter capability.
	UserTraffic TrafficCapability
	// FullConfigApply describes the full configuration apply capability.
	FullConfigApply ApplyCapability
	// ConnectionControl describes the connection control capability.
	ConnectionControl ConnectionCapability
}

// CredentialMaterial is the plaintext credential of a user.
//
// The value never leaves the process in this shape: it is only used inside the
// adapter to build the core specific account message, and every representation
// that leaves the adapter boundary is redacted.
type CredentialMaterial struct {
	// Protocol is the protocol the credential belongs to.
	Protocol Protocol
	// Secret is the Trojan password or the VLESS UUID.
	Secret string
	// Flow is the VLESS flow setting, for example "xtls-rprx-vision".
	Flow string
	// Encryption is the VLESS encryption setting.
	Encryption string
}

// Redacted returns a copy of the credential without the secret.
func (c CredentialMaterial) Redacted() CredentialMaterial {
	c.Secret = ""
	return c
}

// HasSecret reports whether the credential carries a secret.
func (c CredentialMaterial) HasSecret() bool { return c.Secret != "" }

// RuntimeUser is a user as it exists in the running core.
type RuntimeUser struct {
	// RuntimeKey identifies the user inside the core. In Xray it is the
	// user email.
	RuntimeKey string
	// Protocol is the protocol of the user.
	Protocol Protocol
	// Level is the policy level of the user.
	Level uint32
	// Credential is the credential of the user. Runtime views never carry
	// the secret; see CredentialMaterial.Redacted.
	Credential CredentialMaterial
}

// UserCounter is the traffic counter of one user in one direction.
type UserCounter struct {
	// RuntimeKey identifies the user inside the core.
	RuntimeKey string
	// Direction is the traffic direction.
	Direction Direction
	// Bytes is the counter value.
	Bytes uint64
}

// CoreProcessIdentity identifies the running core process.
//
// The identity is the triple (PID, BootID, StartTicks): the raw starttime
// ticks of /proc/<pid>/stat plus the kernel boot id. StartedAt is a
// wall-clock rendering for display only and must never decide continuity,
// because a system clock adjustment would otherwise look like a restart.
type CoreProcessIdentity struct {
	// PID is the process id of the core, when it is known.
	PID int
	// BootID is the kernel boot id (/proc/sys/kernel/random/boot_id).
	BootID string
	// StartTicks is the raw starttime field of /proc/<pid>/stat, in USER_HZ
	// clock ticks. It is stable across clock adjustments.
	StartTicks uint64
	// StartedAt is the wall-clock start time of the core, when it is known.
	// It is display data, not identity.
	StartedAt time.Time
	// UptimeSeconds is the uptime reported by the core, when it is known.
	UptimeSeconds uint32
}

// CounterSnapshot is a point-in-time view of the user traffic counters.
type CounterSnapshot struct {
	// ObservedAt is the time the snapshot was taken.
	ObservedAt time.Time
	// Core identifies the core the counters came from.
	Core CoreProcessIdentity
	// Counters holds the counters that the core actually reported. A
	// missing (runtime key, direction) pair means the core did not report
	// that counter, not that the traffic was zero.
	Counters []UserCounter
}

// DesiredConfig is the kernel-independent description of the configuration
// NetDock wants the core to run.
type DesiredConfig struct {
	// Revision is the identifier of the desired revision.
	Revision string
	// Portable renders controlled TLS references (bare file names) instead
	// of local absolute paths. An Agent resolves them inside its tls_dir.
	Portable bool
	// Inbounds are the inbounds the core should expose.
	Inbounds []DesiredInbound
}

// DesiredInbound is a single inbound of a DesiredConfig.
type DesiredInbound struct {
	// Tag is the inbound tag.
	Tag string
	// Protocol is the protocol served by the inbound.
	Protocol Protocol
	// ListenAddress is the address the inbound binds to, for example
	// "0.0.0.0" or a specific address.
	ListenAddress string
	// Port is the listening port.
	Port uint32
	// Enabled reports whether the inbound should be present in the rendered
	// configuration. A disabled inbound keeps its desired state but is not
	// rendered.
	Enabled bool
	// TLS is the TLS configuration of the inbound.
	TLS TLSConfig
	// Users are the users of the inbound.
	Users []DesiredUser
}

// TLSConfig describes the TLS settings of an inbound. Phase 1 serves Trojan
// and VLESS over TLS only; the certificate and key are referenced by path and
// their content never enters the desired state or the rendered configuration.
type TLSConfig struct {
	// Enabled reports whether the inbound serves TLS.
	Enabled bool
	// ServerName is the TLS server name (SNI), when it should be pinned.
	ServerName string
	// CertificatePath is the certificate file path on the node.
	CertificatePath string
	// KeyPath is the private key file path on the node.
	KeyPath string
	// CertificateRef and KeyRef are controlled bare file names inside the
	// node's tls_dir. They are rendered in portable mode.
	CertificateRef string
	KeyRef         string
	// ALPN lists the ALPN protocols to advertise.
	ALPN []string
}

// DesiredUser is a single user of a DesiredInbound.
type DesiredUser struct {
	// RuntimeKey identifies the user inside the core.
	RuntimeKey string
	// Level is the policy level of the user.
	Level uint32
	// Enabled reports whether the user should be present in the rendered
	// configuration. A disabled user keeps its desired state but is not
	// rendered.
	Enabled bool
	// Credential is the credential of the user.
	Credential CredentialMaterial
}

// RenderedConfig is a core specific configuration produced from a
// DesiredConfig.
type RenderedConfig struct {
	// Revision is the identifier of the revision the configuration belongs
	// to.
	Revision string
	// Content is the rendered configuration.
	Content []byte
	// Digest is the digest of Content.
	Digest string
}

// ValidationReport is the result of validating a candidate configuration.
type ValidationReport struct {
	// Valid reports whether the candidate is usable.
	Valid bool
	// Errors lists the problems that were found. The messages are redacted:
	// they never carry a user credential.
	Errors []string
	// Validator identifies the validator that produced the report, for
	// example "xray run -test".
	Validator string
	// BinarySHA256 is the digest of the validator binary, when the
	// validator runs an external binary. It pins the identity of the tool
	// that accepted or rejected a candidate.
	BinarySHA256 string
}

// RuntimeSnapshot is a point-in-time view of the running core.
type RuntimeSnapshot struct {
	// ObservedAt is the time the snapshot was taken.
	ObservedAt time.Time
	// Identity identifies the core.
	Identity CoreIdentity
	// Inbounds holds the observed inbounds.
	Inbounds []InboundSnapshot
}

// InboundSnapshot is the observed state of a single inbound.
type InboundSnapshot struct {
	// Tag is the inbound tag.
	Tag string
	// Users are the observed users.
	Users []RuntimeUser
	// Complete reports whether the user list is authoritative. A partial
	// list must never be treated as an empty authoritative set.
	Complete bool
}

// ActivationRequest asks the core to activate a configuration.
type ActivationRequest struct {
	// Revision is the revision to activate.
	Revision string
	// Content is the rendered configuration.
	Content []byte
}

// ActivationResult describes the outcome of an activation.
type ActivationResult struct {
	// Revision is the revision that is active after the operation.
	Revision string
	// AppliedAt is the time the revision became active.
	AppliedAt time.Time
	// Healthy reports whether the runtime and protocol level health checks
	// passed.
	Healthy bool
}

// RollbackRequest asks the core to roll back to a previous revision.
type RollbackRequest struct {
	// Revision is the revision to roll back to.
	Revision string
}

// ProcessStatus describes the state of the core process.
type ProcessStatus struct {
	// Running reports whether the process is running.
	Running bool
	// PID is the process id.
	PID int
	// StartedAt is the start time of the process.
	StartedAt time.Time
}
