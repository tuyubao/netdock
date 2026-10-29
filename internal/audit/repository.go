package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/database"
	"netdock/internal/secret"
)

// ErrAppendOnly reports an attempt to change or remove an audit record.
var ErrAppendOnly = errors.New("audit: the audit log is append-only")

const insertEventSQL = `
INSERT INTO audit_logs
    (id, actor_type, actor_id, action, resource_type, resource_id, request_id, outcome, details_json, created_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// Repository stores audit records. It only appends: there is no way to modify
// or remove a record through this type.
type Repository struct {
	db       *sql.DB
	redactor *secret.Redactor
}

// NewRepository returns a repository that writes to db. A nil redactor is
// replaced by the default one.
func NewRepository(db *sql.DB, redactor *secret.Redactor) *Repository {
	if redactor == nil {
		redactor = secret.NewRedactor()
	}
	return &Repository{db: db, redactor: redactor}
}

// Append writes one audit record.
//
// The record is validated first, its metadata is redacted, and the insert
// runs inside a single write transaction so that a record is either fully
// stored or not stored at all.
func (r *Repository) Append(ctx context.Context, event Event) error {
	if err := validateEvent(event); err != nil {
		return err
	}
	if event.ID == "" {
		event.ID = ulid.Make().String()
	}
	if event.CreatedAtMs <= 0 {
		event.CreatedAtMs = time.Now().UTC().UnixMilli()
	}

	details, err := r.encodeDetails(event.Details)
	if err != nil {
		return err
	}

	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, insertEventSQL,
			event.ID,
			string(event.ActorType),
			nullable(event.ActorID),
			event.Action,
			event.ResourceType,
			nullable(event.ResourceID),
			nullable(event.RequestID),
			string(event.Outcome),
			details,
			event.CreatedAtMs,
		)
		if err != nil {
			return fmt.Errorf("audit: insert event: %w", err)
		}
		return nil
	})
}

// Update always fails: an audit record is immutable.
func (r *Repository) Update(ctx context.Context, id string, details map[string]any) error {
	return fmt.Errorf("%w: record %s cannot be updated", ErrAppendOnly, id)
}

// Delete always fails: an audit record is immutable.
func (r *Repository) Delete(ctx context.Context, id string) error {
	return fmt.Errorf("%w: record %s cannot be deleted", ErrAppendOnly, id)
}

// encodeDetails turns the metadata of an event into the JSON document that is
// stored in the record.
//
// Only reviewed keys with scalar values survive, and every value is passed
// through the redactor first.
func (r *Repository) encodeDetails(details map[string]any) (string, error) {
	if len(details) == 0 {
		return "{}", nil
	}

	// Fail fast when a value cannot be encoded. Silently dropping it would
	// make the audit trail incomplete without any indication.
	if _, err := json.Marshal(details); err != nil {
		return "", fmt.Errorf("audit: details are not serializable: %w", err)
	}

	redacted, ok := r.redactor.Redact(details).(map[string]any)
	if !ok {
		return "{}", nil
	}

	filtered := make(map[string]any, len(redacted))
	for key, value := range redacted {
		if !AllowedDetailKeys[key] {
			continue
		}
		if !isScalarMetadata(value) {
			continue
		}
		filtered[key] = value
	}

	encoded, err := json.Marshal(filtered)
	if err != nil {
		return "", fmt.Errorf("audit: encode details: %w", err)
	}
	return string(encoded), nil
}

// isScalarMetadata reports whether a value is a scalar or a list of scalars.
// Nested objects are refused: an audit record must not become a container for
// arbitrary request bodies.
func isScalarMetadata(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string, bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	case []any:
		for _, item := range v {
			if !isScalarMetadata(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// validateEvent checks the mandatory fields of an event.
func validateEvent(event Event) error {
	if strings.TrimSpace(event.Action) == "" {
		return errors.New("audit: action must not be empty")
	}
	if strings.TrimSpace(event.ResourceType) == "" {
		return errors.New("audit: resource type must not be empty")
	}
	switch event.ActorType {
	case ActorAdmin, ActorSystem:
	default:
		return fmt.Errorf("audit: unknown actor type %q", event.ActorType)
	}
	switch event.Outcome {
	case OutcomeSuccess, OutcomeFailure:
	default:
		return fmt.Errorf("audit: unknown outcome %q", event.Outcome)
	}
	return nil
}

// nullable maps an empty string to a NULL column value.
func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}
