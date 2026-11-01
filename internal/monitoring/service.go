package monitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/core"
	"netdock/internal/database"
)

const maxDetailsBytes = 4096

// Service owns the event state machine and deduplication.
type Service struct {
	db         *sql.DB
	webhooks   *WebhookStore
	deliveries *DeliveryQueue
	audits     *audit.Repository
	logger     *slog.Logger
	now        func() time.Time
}

// ServiceConfig wires event persistence and optional notifications.
type ServiceConfig struct {
	DB         *sql.DB
	Webhooks   *WebhookStore
	Deliveries *DeliveryQueue
	Audits     *audit.Repository
	Logger     *slog.Logger
	Now        func() time.Time
}

// NewService returns an event service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "monitoring.NewService", "database is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{db: cfg.DB, webhooks: cfg.Webhooks, deliveries: cfg.Deliveries,
		audits: cfg.Audits, logger: logger, now: now}, nil
}

// Reconcile replaces the active signal set of one kind/node scope. New
// signals open or update events; missing signals resolve events. HTTP
// liveness is never used as a health input here.
func (s *Service) Reconcile(ctx context.Context, kind, nodeID string, signals []Signal) error {
	const op = "monitoring.Service.Reconcile"
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return core.NewError(core.ErrInvalidArgument, op, "kind is required")
	}
	now := s.now().UnixMilli()
	active := make(map[string]bool, len(signals))
	type transition struct {
		event      Event
		transition Transition
	}
	var transitions []transition
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, signal := range signals {
			if err := validateSignal(signal, kind); err != nil {
				return core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
			}
			active[signal.Fingerprint] = true
			details, err := encodeDetails(signal.Details)
			if err != nil {
				return err
			}
			var (
				id       string
				state    string
				severity string
			)
			err = tx.QueryRowContext(ctx, `
				SELECT id, state, severity FROM monitor_events
				WHERE fingerprint = ? AND state IN ('OPEN','ACKNOWLEDGED')`, signal.Fingerprint).Scan(&id, &state, &severity)
			if errors.Is(err, sql.ErrNoRows) {
				event := Event{
					ID: ulid.Make().String(), Fingerprint: signal.Fingerprint, Kind: kind,
					Severity: signal.Severity, State: StateOpen, NodeID: nodeID,
					ResourceType: signal.ResourceType, ResourceID: signal.ResourceID,
					Title: signal.Title, Details: details,
					OccurrenceCount: 1, FirstSeenAtMs: now, LastSeenAtMs: now,
					CreatedAtMs: now, UpdatedAtMs: now,
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO monitor_events
						(id, fingerprint, kind, severity, state, node_id, resource_type, resource_id,
						 title, details_json, occurrence_count, first_seen_at_ms, last_seen_at_ms,
						 created_at_ms, updated_at_ms)
					VALUES (?, ?, ?, ?, 'OPEN', ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`,
					event.ID, event.Fingerprint, event.Kind, event.Severity, nullable(nodeID),
					event.ResourceType, event.ResourceID, event.Title, string(details), now, now, now, now); err != nil {
					if isUniqueViolation(err) {
						// Another collector won the race; update it below on
						// the next pass. Never fail the whole reconciliation.
						continue
					}
					return err
				}
				transitions = append(transitions, transition{event: event, transition: TransitionOpen})
				continue
			}
			if err != nil {
				return err
			}
			nextSeverity := severity
			if severityRank(signal.Severity) > severityRank(Severity(severity)) {
				nextSeverity = string(signal.Severity)
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE monitor_events SET severity = ?, title = ?, details_json = ?,
					resource_type = ?, resource_id = ?, last_seen_at_ms = ?,
					occurrence_count = occurrence_count + 1, updated_at_ms = ?
				WHERE id = ?`, nextSeverity, signal.Title, string(details),
				signal.ResourceType, signal.ResourceID, now, now, id); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, eventColumns+`
			WHERE kind = ? AND state IN ('OPEN','ACKNOWLEDGED')
			  AND (node_id = ? OR (node_id IS NULL AND ? = ''))`, kind, nodeID, nodeID)
		if err != nil {
			return err
		}
		var toResolve []Event
		for rows.Next() {
			event, err := scanEvent(rows)
			if err != nil {
				rows.Close()
				return err
			}
			if !active[event.Fingerprint] {
				toResolve = append(toResolve, *event)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, event := range toResolve {
			if _, err := tx.ExecContext(ctx, `
				UPDATE monitor_events SET state = 'RESOLVED', resolved_at_ms = ?, updated_at_ms = ?
				WHERE id = ? AND state != 'RESOLVED'`, now, now, event.ID); err != nil {
				return err
			}
			event.State = StateResolved
			event.ResolvedAtMs = &now
			transitions = append(transitions, transition{event: event, transition: TransitionResolved})
		}
		return nil
	})
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "reconcile monitor events: %v", err)
	}
	for _, item := range transitions {
		s.enqueue(ctx, item.event, item.transition)
	}
	return nil
}

// Acknowledge moves an OPEN event to ACKNOWLEDGED. A repeated acknowledgement
// is idempotent; a resolved event cannot be acknowledged.
func (s *Service) Acknowledge(ctx context.Context, eventID, adminID string) (*Event, error) {
	const op = "monitoring.Service.Acknowledge"
	now := s.now().UnixMilli()
	var event *Event
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, eventColumns+` WHERE id = ?`, eventID)
		loaded, err := scanEvent(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEventNotFound
		}
		if err != nil {
			return err
		}
		if loaded.State == StateResolved {
			return ErrEventResolved
		}
		if loaded.State == StateAcknowledged {
			event = loaded
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE monitor_events SET state = 'ACKNOWLEDGED', acknowledged_at_ms = ?,
				acknowledged_by_admin_id = ?, updated_at_ms = ?
			WHERE id = ? AND state = 'OPEN'`, now, nullable(adminID), now, eventID); err != nil {
			return err
		}
		loaded.State = StateAcknowledged
		loaded.AcknowledgedAtMs = &now
		loaded.AcknowledgedBy = adminID
		loaded.UpdatedAtMs = now
		event = loaded
		return nil
	})
	if errors.Is(err, ErrEventNotFound) {
		return nil, ErrEventNotFound
	}
	if errors.Is(err, ErrEventResolved) {
		return nil, ErrEventResolved
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "acknowledge event: %v", err)
	}
	s.enqueue(ctx, *event, TransitionAcknowledged)
	return event, nil
}

// List returns a bounded event page.
func (s *Service) List(ctx context.Context, filter EventFilter) ([]Event, int, error) {
	const op = "monitoring.Service.List"
	if filter.Limit <= 0 || filter.Limit > 200 || filter.Offset < 0 {
		return nil, 0, ErrInvalidFilter
	}
	if filter.State != "" && filter.State != StateOpen && filter.State != StateAcknowledged && filter.State != StateResolved {
		return nil, 0, ErrInvalidFilter
	}
	if filter.Severity != "" && filter.Severity != SeverityInfo && filter.Severity != SeverityWarning && filter.Severity != SeverityCritical {
		return nil, 0, ErrInvalidFilter
	}
	query := eventColumns + ` WHERE 1=1`
	args := []any{}
	if filter.State != "" {
		query += ` AND state = ?`
		args = append(args, string(filter.State))
	}
	if filter.Severity != "" {
		query += ` AND severity = ?`
		args = append(args, string(filter.Severity))
	}
	if filter.Kind != "" {
		query += ` AND kind = ?`
		args = append(args, filter.Kind)
	}
	if filter.NodeID != "" {
		query += ` AND node_id = ?`
		args = append(args, filter.NodeID)
	}
	var total int
	countQuery := strings.Replace(query, eventColumns, `SELECT COUNT(*) FROM monitor_events`, 1)
	if err := s.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, core.NewErrorf(core.ErrUnavailable, op, "count events: %v", err)
	}
	query += ` ORDER BY last_seen_at_ms DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, filter.Limit, filter.Offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, core.NewErrorf(core.ErrUnavailable, op, "read events: %v", err)
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, 0, core.NewErrorf(core.ErrUnavailable, op, "scan event: %v", err)
		}
		out = append(out, *event)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, core.NewErrorf(core.ErrUnavailable, op, "read events: %v", err)
	}
	return out, total, nil
}

// Summary aggregates unresolved events for the Dashboard.
func (s *Service) Summary(ctx context.Context) (*Summary, error) {
	const op = "monitoring.Service.Summary"
	summary := &Summary{}
	rows, err := s.db.QueryContext(ctx, `
		SELECT state, severity, COUNT(*), COALESCE(MAX(last_seen_at_ms), 0)
		FROM monitor_events GROUP BY state, severity`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "summarize events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state, severity string
		var count int
		var lastSeen int64
		if err := rows.Scan(&state, &severity, &count, &lastSeen); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan summary: %v", err)
		}
		if lastSeen > summary.LastSeenAtMs {
			summary.LastSeenAtMs = lastSeen
		}
		switch State(state) {
		case StateOpen:
			summary.Open += count
			summary.Unresolved += count
			addSeverity(summary, Severity(severity), count)
		case StateAcknowledged:
			summary.Acknowledged += count
			summary.Unresolved += count
			addSeverity(summary, Severity(severity), count)
		case StateResolved:
			summary.Resolved += count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read summary: %v", err)
	}
	return summary, nil
}

func addSeverity(summary *Summary, severity Severity, count int) {
	switch severity {
	case SeverityCritical:
		summary.Critical += count
	case SeverityWarning:
		summary.Warning += count
	case SeverityInfo:
		summary.Info += count
	}
}

const eventColumns = `
	SELECT id, fingerprint, kind, severity, state, COALESCE(node_id,''), resource_type,
	       resource_id, title, details_json, occurrence_count, first_seen_at_ms,
	       last_seen_at_ms, acknowledged_at_ms, COALESCE(acknowledged_by_admin_id,''),
	       resolved_at_ms, created_at_ms, updated_at_ms
	FROM monitor_events`

func scanEvent(row interface{ Scan(...any) error }) (*Event, error) {
	var (
		event                 Event
		kind, severity, state string
		details               []byte
		ackAt, resolvedAt     sql.NullInt64
	)
	if err := row.Scan(&event.ID, &event.Fingerprint, &kind, &severity, &state, &event.NodeID,
		&event.ResourceType, &event.ResourceID, &event.Title, &details,
		&event.OccurrenceCount, &event.FirstSeenAtMs, &event.LastSeenAtMs, &ackAt,
		&event.AcknowledgedBy, &resolvedAt, &event.CreatedAtMs, &event.UpdatedAtMs); err != nil {
		return nil, err
	}
	event.Kind = kind
	event.Severity = Severity(severity)
	event.State = State(state)
	event.Details = json.RawMessage(details)
	if ackAt.Valid {
		event.AcknowledgedAtMs = &ackAt.Int64
	}
	if resolvedAt.Valid {
		event.ResolvedAtMs = &resolvedAt.Int64
	}
	return &event, nil
}

func validateSignal(signal Signal, kind string) error {
	if strings.TrimSpace(signal.Fingerprint) == "" || len(signal.Fingerprint) > 256 {
		return fmt.Errorf("signal fingerprint is invalid")
	}
	if signal.Kind != kind {
		return fmt.Errorf("signal kind does not match its scope")
	}
	if severityRank(signal.Severity) == 0 {
		return fmt.Errorf("signal severity is invalid")
	}
	if strings.TrimSpace(signal.Title) == "" || len(signal.Title) > 512 {
		return fmt.Errorf("signal title is invalid")
	}
	return nil
}

func encodeDetails(details map[string]any) ([]byte, error) {
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return nil, fmt.Errorf("monitoring: encode details: %w", err)
	}
	if len(encoded) > maxDetailsBytes {
		return []byte(`{"note":"details exceeded the bounded size"}`), nil
	}
	return encoded, nil
}

func nullable(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

func (s *Service) enqueue(ctx context.Context, event Event, transition Transition) {
	if s.webhooks == nil || s.deliveries == nil {
		return
	}
	enabled, err := s.webhooks.Enabled(ctx)
	if err != nil || !enabled {
		return
	}
	if err := s.deliveries.Enqueue(ctx, event, transition, s.now()); err != nil {
		s.logger.Warn("webhook delivery enqueue failed", slog.String("event_id", event.ID))
	}
}
