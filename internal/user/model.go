// Package user owns the desired user state, the runtime user operations and
// the reconciliation between SQLite, the recovery checkpoint and the running
// core.
//
// The package is the P1.4 implementation of ARCHITECTURE_DESIGN.md section 6.
// It depends on the coordination lease (Task 5) for every node mutation, on
// the config checkpointer (Task 6) for the recovery checkpoint that precedes
// every runtime mutation, and on the core runtime interfaces (Task 4) for the
// HandlerService operations and observations.
//
// Two axes are kept strictly apart:
//
//   - presence: whether the runtime key exists in the running core. It is
//     observable through ListRuntimeUsers and drives sync_state up to
//     IN_SYNC.
//   - credential content: whether the runtime credential material equals the
//     desired one. The current core API redacts credentials, so content
//     consistency is never claimed from an observation; the fingerprint and
//     the UNKNOWN/UNVERIFIABLE/VERIFIED vocabulary record exactly what is
//     known.
package user

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"netdock/internal/core"
)

// RevokeMode is the removal policy chosen by the caller. It implements the
// policy boundary of ARCHITECTURE_DESIGN.md section 6.5.
type RevokeMode string

const (
	// RevokeRejectNew removes the user through HandlerService. Existing
	// authenticated connections keep working; new authentications are
	// rejected. This is the default, lossless mode.
	RevokeRejectNew RevokeMode = "REJECT_NEW"
	// RevokeDropAll restarts the whole core after the checkpoint. It drops
	// every connection on the node, not only the target user. It needs a
	// controlled global restart and is not implemented in this task.
	RevokeDropAll RevokeMode = "RESTART_CORE_DROP_ALL"
)

// OperationKind is the kind of a runtime user operation, fixed by the
// runtime_user_operations CHECK constraint.
type OperationKind string

const (
	// OperationKindAdd adds a user to the runtime.
	OperationKindAdd OperationKind = "ADD"
	// OperationKindRemove removes a user from the runtime.
	OperationKindRemove OperationKind = "REMOVE"
	// OperationKindReplace removes the old credential and adds the new one.
	OperationKindReplace OperationKind = "REPLACE"
)

// OperationState is the lifecycle state of a runtime user operation, fixed
// by the runtime_user_operations CHECK constraint.
type OperationState string

const (
	// OperationStatePending is a queued operation that no worker claimed.
	OperationStatePending OperationState = "PENDING"
	// OperationStateCheckingpoint runs the recovery checkpoint.
	OperationStateCheckingpoint OperationState = "CHECKPOINTING"
	// OperationStateApplyingRuntime runs the HandlerService mutation.
	OperationStateApplyingRuntime OperationState = "APPLYING_RUNTIME"
	// OperationStateVerifying reads the runtime back.
	OperationStateVerifying OperationState = "VERIFYING"
	// OperationStateSucceeded is terminal: the runtime observation matched.
	OperationStateSucceeded OperationState = "SUCCEEDED"
	// OperationStateRetryable is recoverable: the outcome is unknown or the
	// runtime could not be observed, and a later attempt must re-verify.
	OperationStateRetryable OperationState = "RETRYABLE"
	// OperationStateFailed is terminal: the operation cannot succeed as the
	// desired state currently stands.
	OperationStateFailed OperationState = "FAILED"
	// OperationStateSuperseded is terminal: a newer desired generation made
	// the operation stale before it produced a side effect.
	OperationStateSuperseded OperationState = "SUPERSEDED"
)

// terminalOperationStates lists the states a worker never picks up again.
func (s OperationState) terminal() bool {
	switch s {
	case OperationStateSucceeded, OperationStateFailed, OperationStateSuperseded:
		return true
	}
	return false
}

// openOperationStates lists the states that still represent outstanding
// work, whether claimed or not.
func (s OperationState) open() bool {
	switch s {
	case OperationStatePending, OperationStateRetryable,
		OperationStateCheckingpoint, OperationStateApplyingRuntime, OperationStateVerifying:
		return true
	}
	return false
}

// SyncState is the credential synchronization state, fixed by the
// user_credentials CHECK constraint of migration 0001. Its vocabulary is
// deliberately unchanged by this task.
type SyncState string

const (
	// SyncPending is a credential whose desired state changed and no
	// synchronization ran yet.
	SyncPending SyncState = "PENDING"
	// SyncCheckingpoint runs the recovery checkpoint.
	SyncCheckingpoint SyncState = "CHECKPOINTING"
	// SyncApplyingRuntime runs the runtime mutation.
	SyncApplyingRuntime SyncState = "APPLYING_RUNTIME"
	// SyncVerifying reads the runtime back.
	SyncVerifying SyncState = "VERIFYING"
	// SyncInSync means the desired generation, the active recovery revision
	// generation and a fresh runtime observation agree on the presence of
	// the credential. It says nothing about the credential content: see
	// VerifiedState.
	SyncInSync SyncState = "IN_SYNC"
	// SyncDrifted means the runtime could not be observed or does not match
	// the desired state.
	SyncDrifted SyncState = "DRIFTED"
	// SyncError means the desired state itself cannot be applied.
	SyncError SyncState = "ERROR"
)

// VerifiedState is the credential content comparison axis, added by
// migration 0002. It is explicit about what the comparison can claim.
type VerifiedState string

const (
	// VerifiedVerified means a trustworthy actual credential comparison
	// succeeded. This task never writes it: no such evidence source exists,
	// and it must never be inferred from desired state or checkpoint
	// content alone.
	VerifiedVerified VerifiedState = "VERIFIED"
	// VerifiedUnknown is the default: no comparison basis exists.
	VerifiedUnknown VerifiedState = "UNKNOWN"
	// VerifiedUnverifiable means a fresh runtime observation happened but
	// the core API redacts credential material, so content equality cannot
	// be checked.
	VerifiedUnverifiable VerifiedState = "UNVERIFIABLE"
)

// Operation is one persisted runtime user operation.
type Operation struct {
	// ID is the operation identifier (a ULID).
	ID string
	// NodeID is the node the operation targets.
	NodeID string
	// CredentialID is the credential the operation mutates.
	CredentialID string
	// RuntimeKey is the runtime key of the credential.
	RuntimeKey string
	// Kind is the operation kind.
	Kind OperationKind
	// RevokeMode is the removal policy for revoke operations; empty
	// otherwise.
	RevokeMode RevokeMode
	// TargetGeneration is the desired generation the operation was
	// rendered at.
	TargetGeneration int64
	// FencingToken is the token of the lease that currently owns the
	// operation.
	FencingToken int64
	// State is the lifecycle state.
	State OperationState
	// Attempts counts the processing attempts.
	Attempts int
	// NextAttemptAtMs is the earliest retry time for RETRYABLE operations.
	NextAttemptAtMs *int64
	// IdempotencyKey deduplicates the desired write that produced it.
	IdempotencyKey string
	// ErrorCode is the last classified error code, redacted.
	ErrorCode string
	// ErrorMessage is the last error message, redacted. It never carries a
	// credential or a fingerprint.
	ErrorMessage string
	// CreatedAtMs is the creation time from the database clock.
	CreatedAtMs int64
	// UpdatedAtMs is the last update time from the database clock.
	UpdatedAtMs int64
}

// User is the business state of one user, fixed by the users CHECK
// constraint.
type User struct {
	// ID is the user identifier.
	ID string
	// DisplayName is the human readable name.
	DisplayName string
	// Status is the business lifecycle state.
	Status string
	// CreatedAtMs is the creation time from the database clock.
	CreatedAtMs int64
	// UpdatedAtMs is the last update time from the database clock.
	UpdatedAtMs int64
}

// Credential is one user credential, including the decrypted secret when it
// was loaded from the repository. The struct is in-memory only: the secret
// is never persisted in this shape.
type Credential struct {
	// ID is the credential identifier.
	ID string
	// UserID is the owning user.
	UserID string
	// InboundID is the inbound the credential belongs to.
	InboundID string
	// Protocol is the protocol of the credential.
	Protocol core.Protocol
	// RuntimeKey identifies the user inside the core.
	RuntimeKey string
	// Secret is the decrypted credential secret. It exists only in memory.
	Secret []byte
	// DesiredPresent reports whether the desired state contains the
	// credential.
	DesiredPresent bool
	Assigned       bool
	// SyncState is the synchronization state.
	SyncState SyncState
	// Verified is the credential content comparison state.
	Verified VerifiedState
	// Fingerprint is the HMAC-SHA-256 fingerprint of the secret. It is
	// sensitive material and never logged.
	Fingerprint string
	// ObservedPresent reports the presence observed by the last successful
	// runtime read; nil before the first observation.
	ObservedPresent *bool
	// Generation is the desired generation this credential state was
	// written at.
	Generation int64
	// CreatedAtMs and UpdatedAtMs come from the database clock.
	CreatedAtMs, UpdatedAtMs int64
}

// Inbound is the part of an inbound row the user package needs.
type Inbound struct {
	// ID is the inbound identifier.
	ID string
	// NodeID is the node the inbound belongs to.
	NodeID string
	// Tag is the inbound tag in the rendered configuration.
	Tag string
	// Protocol is the served protocol.
	Protocol core.Protocol
	// TLSJSON is the raw tls_json column.
	TLSJSON []byte
	// TransportJSON is the raw transport_json column.
	TransportJSON []byte
	// ListenAddress and ListenPort describe the listener.
	ListenAddress string
	ListenPort    uint32
	// Enabled reports whether the inbound is rendered.
	Enabled bool
}

// DesiredSnapshot is the complete desired configuration of a node at one
// generation, the input of the recovery checkpoint.
type DesiredSnapshot struct {
	// NodeID is the node the snapshot belongs to.
	NodeID string
	// Generation is the desired generation the snapshot was read at.
	Generation int64
	// Config is the kernel independent desired configuration.
	Config core.DesiredConfig
}

// ReconcileReport describes one reconciliation pass. It never carries
// credential material.
type ReconcileReport struct {
	// NodeID is the node that was reconciled.
	NodeID string
	// Generation is the desired generation the pass operated at.
	Generation int64
	// Created lists the corrective operations the pass created. An empty
	// list on a complete pass means the runtime matched the desired state.
	Created []*Operation
	// DriftWarnings lists runtime users the pass deliberately did not
	// touch, with the reason.
	DriftWarnings []string
	// Complete reports whether the runtime view was authoritative.
	Complete bool
	// CredentialVerification reports what the pass can claim about
	// credential content. The current API redacts credentials, so it is
	// always UNVERIFIABLE.
	CredentialVerification string
}

// Business statuses of the users table, mirrored here so the package does
// not scatter literals.
const (
	userStatusActive    = "ACTIVE"
	userStatusSuspended = "SUSPENDED"
	userStatusRevoking  = "REVOKING"
	userStatusRevoked   = "REVOKED"
	userStatusError     = "ERROR"
)

// Error classes of this package.
var (
	// ErrOperationStale marks an operation whose desired generation moved
	// on; the operation was superseded instead of executed.
	ErrOperationStale = errors.New("user: operation is stale")
	// ErrStateTransition marks an invalid business state transition, for
	// example suspending a user that is not active.
	ErrStateTransition = errors.New("user: invalid state transition")
	// ErrOperationNotRetryable marks a retry of an operation that is not
	// RETRYABLE or FAILED.
	ErrOperationNotRetryable = errors.New("user: operation is not retryable")
)

// namespacePrefix is the runtime key namespace NetDock manages. Runtime
// users outside it are never touched automatically.
const namespacePrefix = "nd:"

// leaseTTL bounds the short desired-write lease; the worker and reconciler
// use their own constants in operation.go and reconciler.go.
const desiredWriteLeaseTTL = 30 * time.Second

// discardLogHandler drops every log record; it is the default when no
// logger is configured.
type discardLogHandler struct{}

func (discardLogHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardLogHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardLogHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardLogHandler{} }
func (discardLogHandler) WithGroup(string) slog.Handler             { return discardLogHandler{} }

// protocolFromDB normalizes the lowercase protocol values of the database
// into the canonical core.Protocol constants.
func protocolFromDB(value string) core.Protocol {
	switch strings.ToLower(value) {
	case "trojan":
		return core.ProtocolTrojan
	case "vless":
		return core.ProtocolVLESS
	default:
		return core.ProtocolUnknown
	}
}

// protocolToDB renders the canonical protocol constant into the lowercase
// database value fixed by the CHECK constraints.
func protocolToDB(protocol core.Protocol) string {
	return strings.ToLower(string(protocol))
}
