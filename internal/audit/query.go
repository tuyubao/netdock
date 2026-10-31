package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidQuery marks an audit query that violates the reviewed bounds.
var ErrInvalidQuery = errors.New("audit: invalid query")

// Query bounds. Every audit read is bounded by count and, when a time range
// is supplied, by a maximum span.
const (
	// DefaultAuditLimit is the page size when the caller omits one.
	DefaultAuditLimit = 50
	// MaxAuditLimit caps one page.
	MaxAuditLimit = 200
	// MaxAuditOffset caps deep pagination.
	MaxAuditOffset = 100000
	// MaxAuditSpanMs caps an explicit time range (366 days).
	MaxAuditSpanMs int64 = 366 * 24 * 60 * 60 * 1000
	// maxAuditFilterLength caps a text filter.
	maxAuditFilterLength = 128
)

// QueryFilter selects audit records. Empty fields do not filter. SinceMs is
// inclusive and UntilMs is exclusive.
type QueryFilter struct {
	// ActorID filters by administrator/system identifier.
	ActorID string
	// Action filters by the exact action name.
	Action string
	// ResourceType filters by resource type.
	ResourceType string
	// ResourceID filters by resource identifier.
	ResourceID string
	// Outcome filters SUCCESS or FAILURE.
	Outcome Outcome
	// SinceMs and UntilMs bound created_at_ms; zero means unbounded.
	SinceMs, UntilMs int64
	// Limit is the page size (default 50, max 200).
	Limit int
	// Offset skips that many records (max 100000).
	Offset int
}

// Entry is one audit record returned by a query. Details carries only the
// reviewed scalar metadata that was stored.
type Entry struct {
	// ID is the record identifier.
	ID string `json:"id"`
	// ActorType is ADMIN or SYSTEM.
	ActorType string `json:"actor_type"`
	// ActorID identifies the actor, when recorded.
	ActorID string `json:"actor_id,omitempty"`
	// Action is the operation name.
	Action string `json:"action"`
	// ResourceType is the affected resource type.
	ResourceType string `json:"resource_type"`
	// ResourceID identifies the affected resource, when recorded.
	ResourceID string `json:"resource_id,omitempty"`
	// RequestID correlates the request.
	RequestID string `json:"request_id,omitempty"`
	// Outcome is SUCCESS or FAILURE.
	Outcome string `json:"outcome"`
	// Details is the redacted metadata map.
	Details map[string]any `json:"details"`
	// CreatedAtMs is the UTC creation time.
	CreatedAtMs int64 `json:"created_at_ms"`
}

// QueryResult is one bounded audit page.
type QueryResult struct {
	// Entries are the records of this page, newest first.
	Entries []Entry
	// Total is the number of records matching the filters.
	Total int64
	// Limit and Offset echo the applied pagination.
	Limit, Offset int
}

// Query returns a bounded audit page.
func (r *Repository) Query(ctx context.Context, filter QueryFilter) (*QueryResult, error) {
	if err := normalizeQuery(&filter); err != nil {
		return nil, err
	}
	where, args := auditWhere(filter)
	base := ` FROM audit_logs` + where
	var total int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)`+base, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("audit: count records: %w", err)
	}
	query := `SELECT id, actor_type, COALESCE(actor_id,''), action, resource_type,
	       COALESCE(resource_id,''), COALESCE(request_id,''), outcome, details_json, created_at_ms` +
		base + ` ORDER BY created_at_ms DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, filter.Limit, filter.Offset)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("audit: query records: %w", err)
	}
	defer rows.Close()
	result := &QueryResult{Total: total, Limit: filter.Limit, Offset: filter.Offset}
	for rows.Next() {
		var (
			entry   Entry
			details string
		)
		if err := rows.Scan(&entry.ID, &entry.ActorType, &entry.ActorID, &entry.Action,
			&entry.ResourceType, &entry.ResourceID, &entry.RequestID, &entry.Outcome,
			&details, &entry.CreatedAtMs); err != nil {
			return nil, fmt.Errorf("audit: scan record: %w", err)
		}
		entry.Details = map[string]any{}
		if details != "" {
			if err := json.Unmarshal([]byte(details), &entry.Details); err != nil {
				entry.Details = map[string]any{}
			}
		}
		result.Entries = append(result.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit: read records: %w", err)
	}
	if result.Entries == nil {
		result.Entries = []Entry{}
	}
	return result, nil
}

func normalizeQuery(filter *QueryFilter) error {
	filter.ActorID = strings.TrimSpace(filter.ActorID)
	filter.Action = strings.TrimSpace(filter.Action)
	filter.ResourceType = strings.TrimSpace(filter.ResourceType)
	filter.ResourceID = strings.TrimSpace(filter.ResourceID)
	for name, value := range map[string]string{
		"actor_id": filter.ActorID, "action": filter.Action,
		"resource_type": filter.ResourceType, "resource_id": filter.ResourceID,
	} {
		if len(value) > maxAuditFilterLength {
			return fmt.Errorf("%w: %s is too long", ErrInvalidQuery, name)
		}
	}
	switch filter.Outcome {
	case "", OutcomeSuccess, OutcomeFailure:
	default:
		return fmt.Errorf("%w: unknown outcome", ErrInvalidQuery)
	}
	if filter.Limit < 0 || filter.Limit > MaxAuditLimit {
		return fmt.Errorf("%w: limit must be between 0 and %d", ErrInvalidQuery, MaxAuditLimit)
	}
	if filter.Limit == 0 {
		filter.Limit = DefaultAuditLimit
	}
	if filter.Offset < 0 || filter.Offset > MaxAuditOffset {
		return fmt.Errorf("%w: offset must be between 0 and %d", ErrInvalidQuery, MaxAuditOffset)
	}
	if filter.SinceMs < 0 || filter.UntilMs < 0 {
		return fmt.Errorf("%w: timestamps must not be negative", ErrInvalidQuery)
	}
	if filter.UntilMs > 0 && filter.SinceMs > 0 && filter.UntilMs <= filter.SinceMs {
		return fmt.Errorf("%w: until_ms must be greater than since_ms", ErrInvalidQuery)
	}
	span := filter.UntilMs
	if filter.SinceMs > 0 {
		span = filter.UntilMs - filter.SinceMs
	}
	if filter.UntilMs > 0 && span > MaxAuditSpanMs {
		return fmt.Errorf("%w: the time range exceeds %d days", ErrInvalidQuery, MaxAuditSpanMs/(24*60*60*1000))
	}
	return nil
}

func auditWhere(filter QueryFilter) (string, []any) {
	var clauses []string
	var args []any
	add := func(clause string, value any) {
		clauses = append(clauses, clause)
		args = append(args, value)
	}
	if filter.ActorID != "" {
		add(`actor_id = ?`, filter.ActorID)
	}
	if filter.Action != "" {
		add(`action = ?`, filter.Action)
	}
	if filter.ResourceType != "" {
		add(`resource_type = ?`, filter.ResourceType)
	}
	if filter.ResourceID != "" {
		add(`resource_id = ?`, filter.ResourceID)
	}
	if filter.Outcome != "" {
		add(`outcome = ?`, string(filter.Outcome))
	}
	if filter.SinceMs > 0 {
		add(`created_at_ms >= ?`, filter.SinceMs)
	}
	if filter.UntilMs > 0 {
		add(`created_at_ms < ?`, filter.UntilMs)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return ` WHERE ` + strings.Join(clauses, ` AND `), args
}

var _ = sql.ErrNoRows
