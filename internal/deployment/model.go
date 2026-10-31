// Package deployment implements the full configuration release of
// ARCHITECTURE_DESIGN.md section 8: a fenced publish of a validated release
// revision, a controlled Xray restart, layered health verification, an
// automatic rollback to a verified previous revision, and restart recovery.
//
// The deployment holds the common node mutation lease for its whole
// lifetime. Database fencing protects NetDock's own state and can never
// revoke a systemd restart that was already dispatched; an unknown restart
// outcome is therefore resolved by observing the real process identity and
// health, never by assuming success or failure.
package deployment

import (
	"errors"

	"netdock/internal/core"
)

// State is the deployment lifecycle state, fixed by the deployments CHECK
// constraint.
type State string

const (
	// StateValidating renders and validates the candidate.
	StateValidating State = "VALIDATING"
	// StateReady holds a validated candidate before the active file changes.
	StateReady State = "READY"
	// StateApplying has replaced the active file and is restarting the core.
	StateApplying State = "APPLYING"
	// StateVerifying observes process identity and layered health.
	StateVerifying State = "VERIFYING"
	// StateActive is terminal success.
	StateActive State = "ACTIVE"
	// StateRollingBack is restoring the previous verified revision.
	StateRollingBack State = "ROLLING_BACK"
	// StateRolledBack is terminal: the previous revision is active again.
	StateRolledBack State = "ROLLED_BACK"
	// StateRejected is terminal: the candidate never reached the runtime.
	StateRejected State = "REJECTED"
	// StateDegraded is terminal: the active configuration is unknown or the
	// rollback failed; it requires manual handling and must never be
	// overwritten automatically.
	StateDegraded State = "DEGRADED"
)

// terminal reports whether a state is final.
func (s State) terminal() bool {
	switch s {
	case StateActive, StateRolledBack, StateRejected, StateDegraded:
		return true
	}
	return false
}

// open reports whether a state still represents work in progress.
func (s State) open() bool {
	switch s {
	case StateValidating, StateReady, StateApplying, StateVerifying, StateRollingBack:
		return true
	}
	return false
}

// CheckPhase is the deployment phase a health check belongs to.
type CheckPhase string

const (
	PhaseCandidate CheckPhase = "CANDIDATE"
	PhaseActive    CheckPhase = "ACTIVE"
	PhaseRollback  CheckPhase = "ROLLBACK"
)

// Check is one recorded health check result.
type Check struct {
	// DeploymentID is the owning deployment.
	DeploymentID string
	// Phase is the deployment phase.
	Phase CheckPhase
	// CheckType names the health layer.
	CheckType string
	// Status is PASS, FAIL or SKIP.
	Status string
	// DurationMS is the layer duration.
	DurationMS int64
	// Detail is a redacted explanation.
	Detail string
}

// Deployment is one configuration release.
type Deployment struct {
	// ID is the deployment identifier (a ULID).
	ID string
	// NodeID is the node the release targets.
	NodeID string
	// CandidateRevisionID is the release revision being published.
	CandidateRevisionID string
	// PreviousRevisionID is the release revision that was active before,
	// when one existed. Rollback only ever uses this revision.
	PreviousRevisionID string
	// ExpectedActiveHash pins the active file hash the caller observed.
	ExpectedActiveHash string
	// FencingToken is the token of the lease that produced the last
	// transition.
	FencingToken int64
	// State is the lifecycle state.
	State State
	// StartedAtMs is the creation time from the database clock.
	StartedAtMs int64
	// FinishedAtMs is the terminal time, when set.
	FinishedAtMs *int64
	// ErrorCode classifies the terminal failure.
	ErrorCode string
	// ErrorMessage explains the terminal failure without a credential.
	ErrorMessage string
}

// RollbackRequest asks the service to deploy a selected historical RELEASE
// revision as a new controlled deployment.
type RollbackRequest struct {
	// NodeID is the target node.
	NodeID string
	// RevisionID is the RELEASE revision to activate. It must belong to the
	// node and its content must verify against its recorded digest.
	RevisionID string
	// ExpectedActiveHash pins the active file hash the caller observed.
	ExpectedActiveHash string
	// RequestID correlates the audit records with the caller.
	RequestID string
}

// Request asks the service to publish the current desired state.
type Request struct {
	// NodeID is the target node.
	NodeID string
	// ExpectedActiveHash is the active file hash the caller observed. When
	// set, a mismatch rejects the release before anything changes.
	ExpectedActiveHash string
	// RequestID correlates the audit records with the caller.
	RequestID string
}

// Error classes of this package.
var (
	// ErrDeploymentInProgress marks a second live deployment of a node.
	ErrDeploymentInProgress = errors.New("deployment: another deployment is in progress")
	// ErrActiveHashMismatch marks a stale caller view of the active file.
	ErrActiveHashMismatch = errors.New("deployment: the active configuration changed")
	// ErrNoRollbackRevision marks a failed release without a verified
	// previous revision.
	ErrNoRollbackRevision = errors.New("deployment: no verified previous revision")
	// ErrUnknownActiveContent marks an active file that matches neither the
	// candidate nor the previous revision.
	ErrUnknownActiveContent = errors.New("deployment: the active configuration is unknown")
	// ErrInvalidTransition marks a transition that does not match the
	// persisted state.
	ErrInvalidTransition = errors.New("deployment: invalid state transition")
	// ErrOwnershipLost marks a worker that lost the node or the active
	// revision to a newer owner.
	ErrOwnershipLost = errors.New("deployment: ownership lost")
	// ErrInvalidRollbackRevision marks a selected revision that is not a
	// RELEASE revision of the target node.
	ErrInvalidRollbackRevision = errors.New("deployment: the selected revision is not a release of this node")
	// ErrRollbackToActive marks a rollback that selects the already active
	// revision; it would only restart the core without changing content.
	ErrRollbackToActive = errors.New("deployment: the selected revision is already active")
)

// audit actions.
const (
	actionPublish  = "deployment.publish"
	actionRollback = "deployment.rollback"
	actionDegraded = "deployment.degraded"
)

// deploymentLeaseTTL bounds one publish or recovery run.
const deploymentLeaseTTL = 5 * 60 * 1e9 // 5 minutes in nanoseconds

var _ = core.ErrInternal
