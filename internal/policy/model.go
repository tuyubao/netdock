// Package policy evaluates per-user expiry and quota policies against the
// authoritative desired state and the append-only traffic ledger. It never
// estimates unknown traffic: an overlapping traffic gap makes the quota
// INDETERMINATE and suppresses automatic suspension.
package policy

import (
	"context"
	"errors"
)

// Suspender is the narrow application-service capability policy needs. The
// bootstrap adapter delegates to user.Service.Suspend, so policy never reaches
// into Xray or duplicates user lifecycle rules.
type Suspender interface {
	Suspend(ctx context.Context, userID string) error
}

// Action is a configured policy action.
type Action string

const (
	// ActionNone disables the automatic action.
	ActionNone Action = "NONE"
	// ActionSuspend suspends the user through the existing user service.
	ActionSuspend Action = "SUSPEND"
)

// Policy kinds recorded in policy_actions.
const (
	KindExpiry = "EXPIRY"
	KindQuota  = "QUOTA"
)

// Expiry states.
const (
	ExpiryNone = "NONE"
	ExpiryOK   = "OK"
	ExpiryDue  = "DUE"
)

// Quota states.
const (
	QuotaNone          = "NONE"
	QuotaOK            = "OK"
	QuotaExceeded      = "EXCEEDED"
	QuotaIndeterminate = "INDETERMINATE"
)

// Integrity states of the accounting window.
const (
	IntegrityComplete   = "COMPLETE"
	IntegrityIncomplete = "INCOMPLETE"
)

// Action states persisted in policy_actions.
const (
	StatePending         = "PENDING"
	StateTriggering      = "TRIGGERING"
	StateSucceeded       = "SUCCEEDED"
	StateSkippedGap      = "SKIPPED_GAP"
	StateSkippedInactive = "SKIPPED_INACTIVE"
	StateFailed          = "FAILED"
	StateRetryable       = "RETRYABLE"
)

// ActionRecord is one persisted policy trigger.
type ActionRecord struct {
	ID           string
	UserID       string
	Kind         string
	TriggerKey   string
	Action       Action
	State        string
	UsageCycleID string
	Attempts     int
	ErrorCode    string
	DetailsJSON  string
	CreatedAtMs  int64
	UpdatedAtMs  int64
}

// Status is the evaluated policy view of one user.
type Status struct {
	UserID            string
	DisplayName       string
	UserStatus        string
	ExpiresAtMs       *int64
	TrafficLimitBytes *int64
	ExpiryAction      Action
	QuotaAction       Action
	ExpiryState       string
	QuotaState        string
	UsedBytes         int64
	CycleID           string
	CycleStartsAtMs   int64
	GapCount          int
	Integrity         string
	LastAction        *ActionRecord
}

// RunReport summarizes one evaluation pass. It contains no credentials.
type RunReport struct {
	Evaluated  int
	Suspended  int
	SkippedGap int
	Failed     int
}

// Error classes.
var (
	// ErrInvalidAction marks an unknown policy action.
	ErrInvalidAction = errors.New("policy: invalid action")
	// ErrUserNotFound marks a missing user.
	ErrUserNotFound = errors.New("policy: user does not exist")
)
