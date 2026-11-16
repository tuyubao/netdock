// Package audit provides the append-only audit log foundation of NetDock.
//
// An audit record describes one privileged operation. The structure is
// explicit on purpose: an event carries a fixed set of columns plus a small,
// reviewed set of metadata fields. It never carries a request body, a
// credential, or a protobuf payload.
package audit

import (
	"time"

	"github.com/oklog/ulid/v2"
)

// ActorType identifies who performed an audited operation.
type ActorType string

const (
	// ActorAdmin is a human administrator acting through the management API.
	ActorAdmin ActorType = "ADMIN"
	// ActorSystem is the NetDock process itself.
	ActorSystem ActorType = "SYSTEM"
)

// Outcome is the result of an audited operation.
type Outcome string

const (
	// OutcomeSuccess marks a completed operation.
	OutcomeSuccess Outcome = "SUCCESS"
	// OutcomeFailure marks a failed or rejected operation.
	OutcomeFailure Outcome = "FAILURE"
)

// Event describes a single audited operation.
//
// The fields are fixed and explicit. Details holds only metadata whose key is
// listed in AllowedDetailKeys and whose value is a scalar; everything else is
// dropped before the record is written.
type Event struct {
	// ID uniquely identifies the record. It is a ULID, so records are
	// roughly ordered by creation time.
	ID string
	// ActorType is the kind of actor that performed the operation.
	ActorType ActorType
	// ActorID identifies the actor, for example the administrator id.
	ActorID string
	// Action is the operation, for example "user.create".
	Action string
	// ResourceType is the kind of affected object, for example "user".
	ResourceType string
	// ResourceID identifies the affected object.
	ResourceID string
	// RequestID correlates the record with the request that caused it.
	RequestID string
	// Outcome is the result of the operation.
	Outcome Outcome
	// Details holds the reviewed metadata of the operation.
	Details map[string]any
	// CreatedAtMs is the UTC creation time in Unix milliseconds.
	CreatedAtMs int64
}

// NewEvent returns an event with a fresh identifier and creation timestamp.
// The actor is the NetDock process itself; a caller that acts on behalf of an
// administrator overwrites ActorType and ActorID.
func NewEvent(action, resourceType string, outcome Outcome) Event {
	return Event{
		ID:           ulid.Make().String(),
		ActorType:    ActorSystem,
		Action:       action,
		ResourceType: resourceType,
		Outcome:      outcome,
		CreatedAtMs:  time.Now().UTC().UnixMilli(),
	}
}

// AllowedDetailKeys lists the metadata keys an audit record may carry.
//
// The list is deliberately narrow. Adding a key is an explicit, reviewable
// decision; it prevents an audit record from becoming a dump of an arbitrary
// request object. Values of these keys are redacted before they are written,
// so a key that is added here still cannot leak a credential.
var AllowedDetailKeys = map[string]bool{
	// Identifiers.
	"username":        true,
	"display_name":    true,
	"email":           true,
	"user_id":         true,
	"client_id":       true,
	"admin_id":        true,
	"node_id":         true,
	"session_id":      true,
	"request_id":      true,
	"idempotency_key": true,
	"runtime_key":     true,
	"core_epoch":      true,
	"inbound_id":      true,
	"revision_id":     true,
	"deployment_id":   true,
	"pid":             true,

	// Phase 1.1 resource descriptions. They are identifiers or counts only.
	"tag":            true,
	"protocol":       true,
	"revision":       true,
	"state":          true,
	"content_sha256": true,
	"size_bytes":     true,
	"operation_id":   true,
	"role":           true,
	"old_role":       true,

	// Counters and versions.
	"count":         true,
	"index":         true,
	"total":         true,
	"generation":    true,
	"key_version":   true,
	"bytes":         true,
	"duration_ms":   true,
	"traffic_limit": true,

	// Configuration metadata.
	"listen_port":     true,
	"port":            true,
	"level":           true,
	"desired_present": true,
	"changed_fields":  true,

	// Phase 3 identifiers and bounded policy/subscription metadata. These are
	// public identifiers, configured actions, timestamps, counts and byte
	// totals; none is a credential or a token.
	"subscription_id":         true,
	"previous_id":             true,
	"label":                   true,
	"format":                  true,
	"warnings":                true,
	"expected_revision":       true,
	"group_count":             true,
	"rule_count":              true,
	"error_count":             true,
	"advertised_host":         true,
	"expiry_action":           true,
	"quota_action":            true,
	"old_expiry_action":       true,
	"old_quota_action":        true,
	"expires_at_ms":           true,
	"traffic_limit_bytes":     true,
	"old_expires_at_ms":       true,
	"old_traffic_limit_bytes": true,
	"trigger":                 true,
	"used_bytes":              true,
	"limit_bytes":             true,
	"cycle_id":                true,
	"gaps":                    true,
	"gap_count":               true,
	"integrity":               true,
	"data_dir":                true,
	"event_id":                true,
	"kind":                    true,
	"severity":                true,
	"configured":              true,
	"diagnostic_id":           true,
	"serial":                  true,
	"previous_serial":         true,
	"enrollment_id":           true,
	"command_type":            true,
	"command_id":              true,

	// Results.
	"status":     true,
	"result":     true,
	"reason":     true,
	"note":       true,
	"message":    true,
	"error_code": true,
	"source":     true,
	"target":     true,
	"value":      true,
}
