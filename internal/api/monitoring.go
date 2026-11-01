package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/monitoring"
)

// monitorEventDTO is the redacted event representation.
type monitorEventDTO struct {
	ID               string          `json:"id"`
	Fingerprint      string          `json:"fingerprint"`
	Kind             string          `json:"kind"`
	Severity         string          `json:"severity"`
	State            string          `json:"state"`
	NodeID           string          `json:"node_id,omitempty"`
	ResourceType     string          `json:"resource_type,omitempty"`
	ResourceID       string          `json:"resource_id,omitempty"`
	Title            string          `json:"title"`
	Details          json.RawMessage `json:"details,omitempty"`
	OccurrenceCount  int             `json:"occurrence_count"`
	FirstSeenAtMs    int64           `json:"first_seen_at_ms"`
	LastSeenAtMs     int64           `json:"last_seen_at_ms"`
	AcknowledgedAtMs *int64          `json:"acknowledged_at_ms,omitempty"`
	AcknowledgedBy   string          `json:"acknowledged_by,omitempty"`
	ResolvedAtMs     *int64          `json:"resolved_at_ms,omitempty"`
}

func toMonitorEventDTO(event monitoring.Event) monitorEventDTO {
	return monitorEventDTO{
		ID: event.ID, Fingerprint: event.Fingerprint, Kind: event.Kind,
		Severity: string(event.Severity), State: string(event.State), NodeID: event.NodeID,
		ResourceType: event.ResourceType, ResourceID: event.ResourceID, Title: event.Title,
		Details: event.Details, OccurrenceCount: event.OccurrenceCount,
		FirstSeenAtMs: event.FirstSeenAtMs, LastSeenAtMs: event.LastSeenAtMs,
		AcknowledgedAtMs: event.AcknowledgedAtMs, AcknowledgedBy: event.AcknowledgedBy,
		ResolvedAtMs: event.ResolvedAtMs,
	}
}

func (s *server) listMonitorEvents(c *gin.Context) {
	limit, err := parseIntQuery(c, "limit", 50)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	offset, err := parseIntQuery(c, "offset", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "offset is invalid")
		return
	}
	filter := monitoring.EventFilter{
		State:    monitoring.State(strings.ToUpper(strings.TrimSpace(c.Query("state")))),
		Severity: monitoring.Severity(strings.ToUpper(strings.TrimSpace(c.Query("severity")))),
		Kind:     strings.ToUpper(strings.TrimSpace(c.Query("kind"))),
		NodeID:   strings.TrimSpace(c.Query("node_id")),
		Limit:    limit, Offset: offset,
	}
	events, total, err := s.cfg.Monitor.List(c.Request.Context(), filter)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]monitorEventDTO, 0, len(events))
	for _, event := range events {
		out = append(out, toMonitorEventDTO(event))
	}
	c.JSON(http.StatusOK, gin.H{"events": out, "total": total, "limit": filter.Limit, "offset": filter.Offset})
}

func (s *server) acknowledgeMonitorEvent(c *gin.Context) {
	eventID := c.Param("id")
	event, err := s.cfg.Monitor.Acknowledge(c.Request.Context(), eventID, adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "monitor.event.ack", "monitor_event", eventID, map[string]any{
			"event_id": eventID, "error_code": "ACK_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "monitor.event.ack", "monitor_event", event.ID, map[string]any{
		"event_id": event.ID, "kind": event.Kind, "severity": string(event.Severity),
	})
	c.JSON(http.StatusOK, toMonitorEventDTO(*event))
}

func (s *server) monitorSummary(c *gin.Context) {
	summary, err := s.cfg.Monitor.Summary(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, summary)
}

func (s *server) getWebhook(c *gin.Context) {
	view, err := s.cfg.Webhooks.Get(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// webhookPutRequest is the only accepted webhook configuration body.
type webhookPutRequest struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

func (s *server) putWebhook(c *gin.Context) {
	var req webhookPutRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	view, err := s.cfg.Webhooks.Put(c.Request.Context(), req.URL, req.Secret)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "monitor.webhook.update", "webhook", "default", map[string]any{
			"error_code": "WEBHOOK_UPDATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "monitor.webhook.update", "webhook", "default", map[string]any{
		"configured": true,
	})
	c.JSON(http.StatusOK, view)
}

func (s *server) deleteWebhook(c *gin.Context) {
	if err := s.cfg.Webhooks.Delete(c.Request.Context()); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "monitor.webhook.delete", "webhook", "default", map[string]any{
			"error_code": "WEBHOOK_DELETE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "monitor.webhook.delete", "webhook", "default", nil)
	c.Status(http.StatusNoContent)
}
