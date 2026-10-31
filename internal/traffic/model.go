// Package traffic implements the epoch-aware traffic ledger of
// ARCHITECTURE_DESIGN.md section 7.
//
// The ledger is append-only and idempotent: every entry is the delta
// between two observed counter values, keyed by a hash of the whole window,
// so a replayed sample can never double count. Only observable traffic is
// recorded: unknown baselines, counter resets, API outages and crash
// windows become gaps, never fabricated bytes.
package traffic

import (
	"context"
	"errors"

	"netdock/internal/core"
)

// BaselineKind is how the zero point of a counter was established, fixed by
// the traffic_cursors CHECK constraint.
type BaselineKind string

const (
	// BaselineKnownZeroNewUser is a cursor seeded by the user package
	// before the runtime AddUser: the whole first counter is new-user
	// traffic.
	BaselineKnownZeroNewUser BaselineKind = "KNOWN_ZERO_NEW_USER"
	// BaselineKnownZeroNewEpoch is a counter of a fresh core process:
	// counters start at zero by definition.
	BaselineKnownZeroNewEpoch BaselineKind = "KNOWN_ZERO_NEW_EPOCH"
	// BaselineContinuous is a cursor carried over from a previous epoch of
	// the same core process.
	BaselineContinuous BaselineKind = "CONTINUOUS"
	// BaselineUnknownTakeover is a counter whose history predates NetDock:
	// the current value is the baseline and no traffic is fabricated.
	BaselineUnknownTakeover BaselineKind = "UNKNOWN_TAKEOVER"
)

// Epoch is one core process lifetime as observed by the collector.
type Epoch struct {
	// ID is the epoch identifier.
	ID string
	// NodeID is the node the epoch belongs to.
	NodeID string
	// PID is the core process id, nil until an identity was observed.
	PID *int
	// BootID is the kernel boot id of the epoch identity, nil for legacy
	// rows or identity-less epochs.
	BootID *string
	// StartTicks is the raw /proc starttime of the epoch identity, nil for
	// legacy rows or identity-less epochs.
	StartTicks *uint64
	// ProcessStartedMs is the wall-clock process start time, kept for
	// display and for legacy rows only.
	ProcessStartedMs *int64
	// UptimeSeconds is the core-reported uptime, nil until observed.
	UptimeSeconds *uint32
	// Reason is how the epoch was opened.
	Reason string
	// Integrity is OPEN, COMPLETE or INCOMPLETE.
	Integrity string
	// Anomaly explains an INCOMPLETE epoch.
	Anomaly *string
	// OpenedAtMs is the open time from the database clock.
	OpenedAtMs int64
	// LastSampledAtMs is the last successful sample time.
	LastSampledAtMs *int64
	// IncompleteSinceMs marks where the observable history ended.
	IncompleteSinceMs *int64
	// ClosedAtMs is the close time.
	ClosedAtMs *int64
}

// LedgerEntry is one immutable usage ledger row.
type LedgerEntry struct {
	// ID is the entry identifier.
	ID string
	// NodeID, UserID, CredentialID and EpochID locate the entry.
	NodeID, UserID, CredentialID, EpochID string
	// Direction is the traffic direction.
	Direction core.Direction
	// DeltaBytes is the counted traffic of the window.
	DeltaBytes int64
	// CounterBefore and CounterAfter bracket the window.
	CounterBefore, CounterAfter int64
	// ObservedAtMs is the observation time from the database clock.
	ObservedAtMs int64
}

// Gap records an interval whose traffic cannot be attributed.
type Gap struct {
	// ID is the gap identifier.
	ID string
	// NodeID and EpochID locate the gap.
	NodeID, EpochID string
	// RuntimeKey is the affected runtime key, nil for node-wide gaps.
	RuntimeKey *string
	// Reason explains the gap.
	Reason string
	// StartedAtMs and EndedAtMs bracket the interval.
	StartedAtMs int64
	EndedAtMs   *int64
	// LastKnownCounter is the last counter value seen before the gap.
	LastKnownCounter *int64
}

// Cycle is one usage cycle of a user, the logical reset unit.
type Cycle struct {
	// ID is the cycle identifier.
	ID string
	// UserID is the owning user.
	UserID string
	// StartsAtMs and EndsAtMs bracket the cycle.
	StartsAtMs int64
	EndsAtMs   *int64
	// BaselineBytes is the cumulative usage at the cycle start.
	BaselineBytes int64
	// Reason is how the cycle started.
	Reason string
}

// ApplyResult reports what one sample application changed.
type ApplyResult struct {
	// LedgerEntries lists the entries actually inserted (idempotent
	// replays are omitted).
	LedgerEntries []LedgerEntry
	// Gaps lists the gaps recorded by the sample.
	Gaps []Gap
	// NewEpoch is set when the sample detected a counter reset and opened
	// a replacement epoch.
	NewEpoch *Epoch
}

// Gap and epoch reasons, fixed by the CHECK constraints.
const (
	epochReasonDiscovered    = "DISCOVERED"
	epochReasonStart         = "START"
	epochReasonRestart       = "RESTART"
	epochReasonCounterReset  = "COUNTER_RESET"
	epochReasonUnknown       = "UNKNOWN"
	epochIntegrityOpen       = "OPEN"
	epochIntegrityComplete   = "COMPLETE"
	epochIntegrityIncomplete = "INCOMPLETE"
	anomalyAPIUnavailable    = "API_UNAVAILABLE"
	anomalyUngracefulExit    = "UNGRACEFUL_EXIT"
	anomalyCounterReset      = "COUNTER_RESET"
	anomalyIdentityAmbiguous = "IDENTITY_AMBIGUOUS"
	gapReasonUnknownTakeover = "UNKNOWN_TAKEOVER_BASELINE"
	gapReasonAPIUnavailable  = "API_UNAVAILABLE"
	gapReasonCollectorPaused = "COLLECTOR_PAUSED"
	gapReasonUngracefulExit  = "UNGRACEFUL_EXIT"
	gapReasonCounterReset    = "COUNTER_RESET"
	cycleReasonCreated       = "CREATED"
	cycleReasonManualReset   = "MANUAL_RESET"
)

// Error classes of this package.
var (
	// ErrSamplingFailed marks a sample that could not be taken; the
	// collector records a gap for it.
	ErrSamplingFailed = errors.New("traffic: sampling failed")
	// ErrStaleSample marks a sample whose epoch was already replaced. It is
	// never applied: attributing it to the new epoch would mix processes.
	ErrStaleSample = errors.New("traffic: sample belongs to a closed epoch")
)

// ProcessIdentityProbe observes the identity of the core process. The
// production implementation reads the process table; tests inject fakes.
type ProcessIdentityProbe interface {
	// Probe returns the current core process identity. A zero identity
	// means the identity is unknown and continuity cannot be decided.
	Probe(ctx context.Context) (core.CoreProcessIdentity, error)
}
