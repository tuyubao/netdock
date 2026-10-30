// Package config owns configuration revisions and the recovery checkpoint.
//
// A revision is one immutable rendered configuration persisted in SQLite and
// on disk. The recovery checkpoint is the write path dynamic user operations
// use: it renders the complete configuration from a desired snapshot,
// validates it, and atomically replaces the recovery file before any runtime
// mutation is dispatched. Xray loads the recovery file on restart, so the
// checkpoint is what makes a dynamic HandlerService mutation survive a core
// restart.
//
// Package boundaries: this package depends on core types and on the
// coordination lease, but never on Xray protobuf or the Xray adapter. The
// renderer and the validator are injected interfaces.
package config

import (
	"errors"

	"netdock/internal/core"
)

// Kind is the kind of a configuration revision. The set is fixed by the
// config_revisions CHECK constraint.
type Kind string

const (
	// KindDraft is an editable draft. It is not rendered for the core.
	KindDraft Kind = "DRAFT"
	// KindRecovery is a recovery checkpoint: the configuration Xray loads
	// after a restart to keep dynamically managed users.
	KindRecovery Kind = "RECOVERY"
	// KindRelease is a full release revision applied through a controlled
	// restart.
	KindRelease Kind = "RELEASE"
)

func (k Kind) valid() bool {
	switch k {
	case KindDraft, KindRecovery, KindRelease:
		return true
	}
	return false
}

// filePrefix is the lowercase name segment used in revision file names. The
// name is part of the on-disk recovery contract: Inspect parses it.
func (k Kind) filePrefix() string {
	switch k {
	case KindDraft:
		return "draft"
	case KindRelease:
		return "release"
	default:
		return "recovery"
	}
}

// State is the lifecycle state of a revision, fixed by the
// config_revisions CHECK constraint.
type State string

const (
	// StateDraft is an unvalidated draft.
	StateDraft State = "DRAFT"
	// StateValidated passed validation but is not current.
	StateValidated State = "VALIDATED"
	// StateActive is the current revision of its kind for the node.
	StateActive State = "ACTIVE"
	// StateSuperseded was replaced by a newer revision.
	StateSuperseded State = "SUPERSEDED"
	// StateRejected failed validation.
	StateRejected State = "REJECTED"
)

// Revision is one persisted configuration revision.
type Revision struct {
	// ID is the revision identifier (a ULID).
	ID string
	// NodeID is the node the revision belongs to.
	NodeID string
	// Generation is the desired generation the revision was rendered from.
	Generation int64
	// Kind is the revision kind.
	Kind Kind
	// State is the lifecycle state.
	State State
	// ContentPath is the absolute path of the published content file.
	ContentPath string
	// ContentSHA256 is the digest of the content.
	ContentSHA256 string
	// CreatedAtMs is the record creation time, UTC Unix milliseconds from the
	// database clock.
	CreatedAtMs int64
}

// DesiredSnapshot is the desired state a checkpoint is rendered from. The
// generation must match the node's desired generation: the checkpoint is
// only committed when it still does.
type DesiredSnapshot struct {
	// NodeID is the node the snapshot belongs to.
	NodeID string
	// Generation is the desired generation of the snapshot.
	Generation int64
	// Config is the desired configuration. It is the complete input of the
	// renderer; nothing outside it changes the rendered bytes (besides the
	// renderer itself).
	Config core.DesiredConfig
}

// PrepareRequest asks the store to write a candidate file. The content is
// already rendered and validated by the caller.
type PrepareRequest struct {
	// NodeID is the node the revision belongs to.
	NodeID string
	// Generation is the desired generation the content was rendered from.
	Generation int64
	// Kind is the revision kind.
	Kind Kind
	// Content is the rendered configuration.
	Content []byte
}

// PreparedRevision is a candidate file that has been written and fsynced but
// not published. It is still a temporary file: Activate renames it.
type PreparedRevision struct {
	// NodeID is the node the revision belongs to.
	NodeID string
	// Generation is the desired generation the content was rendered from.
	Generation int64
	// Kind is the revision kind.
	Kind Kind
	// TempPath is the temporary file path.
	TempPath string
	// FinalPath is the path the file is renamed to on activation. The name
	// carries the generation and the content digest, so a recovery pass can
	// verify an orphaned file without trusting the database.
	FinalPath string
	// SHA256 is the digest of the content.
	SHA256 string
	// Size is the content size in bytes.
	Size int64
}

// InspectionStatus classifies the on-disk state of a node's recovery files
// against the database.
type InspectionStatus string

const (
	// InspectEmpty means the node has neither a revision record nor a file.
	InspectEmpty InspectionStatus = "EMPTY"
	// InspectConsistent means the newest valid file and the newest database
	// record agree on generation and digest.
	InspectConsistent InspectionStatus = "CONSISTENT"
	// InspectAdoptable means a valid file exists that is newer than the
	// database record (or has no record at all). A crash between the atomic
	// rename and the database commit leaves exactly this state; the caller
	// may adopt the file with Adopt.
	InspectAdoptable InspectionStatus = "ADOPTABLE"
	// InspectConflict means the on-disk state cannot be trusted: an unknown
	// file, a tampered digest, a missing file, or a database record newer
	// than any file. Recovery must not proceed automatically.
	InspectConflict InspectionStatus = "CONFLICT"
)

// CandidateFile is a valid on-disk recovery file that may be adopted.
type CandidateFile struct {
	// NodeID is the node the file belongs to.
	NodeID string
	// Generation is the generation from the file name.
	Generation int64
	// Kind is the revision kind from the file name.
	Kind Kind
	// Path is the absolute path of the file.
	Path string
	// SHA256 is the verified digest of the file content.
	SHA256 string
}

// Inspection is the result of inspecting a node's recovery state.
type Inspection struct {
	// Status classifies the state.
	Status InspectionStatus
	// Active is the newest database revision, when one exists.
	Active *Revision
	// Candidate is the adoptable file, when Status is InspectAdoptable.
	Candidate *CandidateFile
	// Detail explains a non-consistent status. It never carries file
	// content or a credential.
	Detail string
}

// Configuration error classes. Coordination failures (lost lease, moved
// generation, busy database) are returned from package coordination and
// match its sentinels.
var (
	// ErrValidationFailed marks a candidate rejected by the validator.
	ErrValidationFailed = errors.New("config: candidate validation failed")
	// ErrRevisionConflict marks two different contents for the same node,
	// generation, and kind. It means the renderer was not deterministic or
	// the desired state changed without a generation bump.
	ErrRevisionConflict = errors.New("config: revision conflict")
	// ErrNothingToAdopt marks an Adopt call without an adoptable candidate.
	ErrNothingToAdopt = errors.New("config: no adoptable candidate")
)
