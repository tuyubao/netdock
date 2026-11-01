// Package monitoring normalizes runtime signals into persistent, deduplicated
// events, exposes bounded event queries/acknowledgement, and optionally
// delivers signed webhook notifications with SSRF protection.
//
// HTTP liveness is never treated as core health. Only the injected runtime
// snapshot and the worker/deployment/traffic sources can open or resolve an
// event.
package monitoring

import (
	"encoding/json"
	"errors"
)

// Severity is the fixed event severity.
type Severity string

const (
	SeverityInfo     Severity = "INFO"
	SeverityWarning  Severity = "WARNING"
	SeverityCritical Severity = "CRITICAL"
)

// State is the fixed event lifecycle.
type State string

const (
	StateOpen         State = "OPEN"
	StateAcknowledged State = "ACKNOWLEDGED"
	StateResolved     State = "RESOLVED"
)

// Transition is the webhook-visible event change.
type Transition string

const (
	TransitionOpen         Transition = "OPEN"
	TransitionAcknowledged Transition = "ACKNOWLEDGED"
	TransitionResolved     Transition = "RESOLVED"
)

// Signal is one normalized observation. Fingerprint must be stable across
// occurrences and must not contain a credential.
type Signal struct {
	Fingerprint  string
	Kind         string
	Severity     Severity
	Title        string
	NodeID       string
	ResourceType string
	ResourceID   string
	Details      map[string]any
}

// Event is one persisted monitor event.
type Event struct {
	ID               string
	Fingerprint      string
	Kind             string
	Severity         Severity
	State            State
	NodeID           string
	ResourceType     string
	ResourceID       string
	Title            string
	Details          json.RawMessage
	OccurrenceCount  int
	FirstSeenAtMs    int64
	LastSeenAtMs     int64
	AcknowledgedAtMs *int64
	AcknowledgedBy   string
	ResolvedAtMs     *int64
	CreatedAtMs      int64
	UpdatedAtMs      int64
}

// EventFilter bounds an event query.
type EventFilter struct {
	State    State
	Severity Severity
	Kind     string
	NodeID   string
	Limit    int
	Offset   int
}

// Summary is the Dashboard aggregate of unresolved events.
type Summary struct {
	Open         int   `json:"open"`
	Acknowledged int   `json:"acknowledged"`
	Resolved     int   `json:"resolved"`
	Critical     int   `json:"critical"`
	Warning      int   `json:"warning"`
	Info         int   `json:"info"`
	Unresolved   int   `json:"unresolved"`
	LastSeenAtMs int64 `json:"last_seen_at_ms"`
}

// WebhookView is the redacted webhook configuration. It never carries the
// signing secret.
type WebhookView struct {
	Configured bool   `json:"configured"`
	URL        string `json:"url,omitempty"`
	Enabled    bool   `json:"enabled"`
	SecretSet  bool   `json:"secret_set"`
	UpdatedAt  int64  `json:"updated_at_ms,omitempty"`
}

// Error classes.
var (
	// ErrEventNotFound marks a missing event.
	ErrEventNotFound = errors.New("monitoring: event does not exist")
	// ErrEventResolved marks an acknowledgement of a resolved event.
	ErrEventResolved = errors.New("monitoring: event is already resolved")
	// ErrInvalidWebhook marks an invalid webhook URL or secret.
	ErrInvalidWebhook = errors.New("monitoring: webhook configuration is invalid")
	// ErrInvalidFilter marks an out-of-range event filter.
	ErrInvalidFilter = errors.New("monitoring: event filter is invalid")
)

// severityRank orders severities for updates.
func severityRank(value Severity) int {
	switch value {
	case SeverityCritical:
		return 3
	case SeverityWarning:
		return 2
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}
