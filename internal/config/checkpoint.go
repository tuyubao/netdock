package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"netdock/internal/coordination"
	"netdock/internal/core"
)

// Renderer renders a desired configuration into a core configuration. It is
// implemented by the Xray renderer.
type Renderer interface {
	Render(desired core.DesiredConfig) (core.RenderedConfig, error)
}

// Validator validates a candidate file. It is implemented by the pinned Xray
// binary validator.
//
// secrets lists every credential present in the candidate. The validator
// must redact them from the report it returns; the checkpoint passes them for
// exactly that purpose and never persists them itself.
type Validator interface {
	Validate(ctx context.Context, candidatePath string, secrets []string) (core.ValidationReport, error)
}

// CheckpointerConfig configures a Checkpointer.
type CheckpointerConfig struct {
	// Store persists the revision.
	Store *Store
	// Renderer renders the desired snapshot.
	Renderer Renderer
	// Validator validates the candidate before it is published.
	Validator Validator
	// Logger receives operation events. It must never receive a credential.
	// A nil logger discards events.
	Logger *slog.Logger
}

// Checkpointer runs the recovery checkpoint: render, prepare, validate,
// activate.
//
// Order is the contract. The candidate file is validated before the fencing
// check, so an invalid configuration never reaches the recovery path; the
// fencing check and the publication are one transaction, so a stale worker
// can never replace the recovery file of a newer generation.
type Checkpointer struct {
	store     *Store
	renderer  Renderer
	validator Validator
	logger    *slog.Logger
}

// NewCheckpointer returns a checkpointer.
func NewCheckpointer(cfg CheckpointerConfig) (*Checkpointer, error) {
	if cfg.Store == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewCheckpointer", "store is required")
	}
	if cfg.Renderer == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewCheckpointer", "renderer is required")
	}
	if cfg.Validator == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewCheckpointer", "validator is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Checkpointer{
		store:     cfg.Store,
		renderer:  cfg.Renderer,
		validator: cfg.Validator,
		logger:    logger,
	}, nil
}

// Checkpoint renders the snapshot, validates the candidate, and publishes it
// as the active recovery revision, under the given lease.
//
// A validation failure removes the candidate and persists nothing. A fencing
// failure (lost lease or moved desired generation) leaves the previous
// recovery file untouched. On success the revision record and the published
// file agree, which is what Inspect verifies.
func (c *Checkpointer) Checkpoint(ctx context.Context, lease *coordination.Lease, snapshot DesiredSnapshot) (*Revision, error) {
	const op = "config.Checkpointer.Checkpoint"
	if lease == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	if strings.TrimSpace(snapshot.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	if snapshot.NodeID != lease.NodeID {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "lease is for node %q, snapshot for %q", lease.NodeID, snapshot.NodeID)
	}
	if snapshot.Generation < 0 {
		return nil, core.NewError(core.ErrInvalidArgument, op, "generation must not be negative")
	}

	rendered, err := c.renderer.Render(snapshot.Config)
	if err != nil {
		c.logger.Warn("recovery checkpoint could not render the desired state",
			slog.String("node_id", snapshot.NodeID),
			slog.Int64("generation", snapshot.Generation),
			slog.String("error_class", errorClass(err)))
		return nil, err
	}

	prepared, err := c.store.Prepare(ctx, PrepareRequest{
		NodeID:     snapshot.NodeID,
		Generation: snapshot.Generation,
		Kind:       KindRecovery,
		Content:    rendered.Content,
	})
	if err != nil {
		return nil, err
	}

	report, err := c.validator.Validate(ctx, prepared.TempPath, snapshotSecrets(snapshot.Config))
	if err != nil {
		removeCandidate(prepared)
		return nil, err
	}
	if !report.Valid {
		removeCandidate(prepared)
		detail := strings.Join(report.Errors, "; ")
		if detail == "" {
			detail = "the validator rejected the candidate without a message"
		}
		c.logger.Warn("recovery checkpoint candidate was rejected",
			slog.String("node_id", snapshot.NodeID),
			slog.Int64("generation", snapshot.Generation),
			slog.String("validator", report.Validator))
		return nil, core.NewErrorf(ErrValidationFailed, op, "%s", detail)
	}

	revision, err := c.store.Activate(ctx, lease, prepared)
	if err != nil {
		removeCandidate(prepared)
		c.logger.Warn("recovery checkpoint could not be activated",
			slog.String("node_id", snapshot.NodeID),
			slog.Int64("generation", snapshot.Generation),
			slog.String("error_class", errorClass(err)))
		return nil, err
	}

	// The log carries identifiers, never content: the revision file holds the
	// user credentials.
	c.logger.Info("recovery checkpoint activated",
		slog.String("node_id", revision.NodeID),
		slog.Int64("generation", revision.Generation),
		slog.String("revision_id", revision.ID),
		slog.String("content_sha256", revision.ContentSHA256))
	return revision, nil
}

// snapshotSecrets collects every credential of the snapshot. They are only
// used to redact validator output.
func snapshotSecrets(desired core.DesiredConfig) []string {
	var secrets []string
	for _, inbound := range desired.Inbounds {
		for _, user := range inbound.Users {
			if user.Credential.Secret != "" {
				secrets = append(secrets, user.Credential.Secret)
			}
		}
	}
	return secrets
}

// removeCandidate deletes an unpublished candidate. A failure is ignored: the
// candidate is never trusted, and Inspect ignores leftover temp files.
func removeCandidate(prepared *PreparedRevision) {
	if prepared.TempPath != "" {
		_ = os.Remove(prepared.TempPath)
	}
}

// errorClass renders the classified error of an operation for logging. It
// never includes the error detail, which may quote remote output.
func errorClass(err error) string {
	switch {
	case errors.Is(err, coordination.ErrLeaseLost):
		return "LEASE_LOST"
	case errors.Is(err, coordination.ErrLeaseExpired):
		return "LEASE_EXPIRED"
	case errors.Is(err, coordination.ErrGenerationChanged):
		return "GENERATION_CHANGED"
	case errors.Is(err, coordination.ErrBusy):
		return "DATABASE_BUSY"
	case errors.Is(err, ErrValidationFailed):
		return "VALIDATION_FAILED"
	case errors.Is(err, ErrRevisionConflict):
		return "REVISION_CONFLICT"
	case errors.Is(err, core.ErrInvalidArgument):
		return "INVALID_ARGUMENT"
	default:
		return fmt.Sprintf("%v", core.ClassOf(err))
	}
}

// discardLogHandler discards every record; it is the default when no logger
// is configured.
type discardLogHandler struct{}

func (discardLogHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardLogHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardLogHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardLogHandler{} }
func (discardLogHandler) WithGroup(string) slog.Handler             { return discardLogHandler{} }
