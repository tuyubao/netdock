package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/diagnostic"
)

type diagnosticResultDTO struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	DurationMs int64  `json:"duration_ms"`
	Code       string `json:"code,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

type diagnosticRunDTO struct {
	ID           string                `json:"id"`
	NodeID       string                `json:"node_id"`
	InboundID    string                `json:"inbound_id,omitempty"`
	Kind         string                `json:"kind"`
	State        string                `json:"state"`
	StartedAtMs  int64                 `json:"started_at_ms"`
	FinishedAtMs int64                 `json:"finished_at_ms"`
	Results      []diagnosticResultDTO `json:"results"`
	ErrorCode    string                `json:"error_code,omitempty"`
}

func toDiagnosticRunDTO(run *diagnostic.Run) diagnosticRunDTO {
	out := diagnosticRunDTO{
		ID: run.ID, NodeID: run.NodeID, InboundID: run.InboundID, Kind: string(run.Kind),
		State: string(run.State), StartedAtMs: run.StartedAtMs, FinishedAtMs: run.FinishedAtMs,
		ErrorCode: run.ErrorCode, Results: make([]diagnosticResultDTO, 0, len(run.Results)),
	}
	for _, result := range run.Results {
		out.Results = append(out.Results, diagnosticResultDTO{
			Name: result.Name, OK: result.OK, DurationMs: result.DurationMs,
			Code: result.Code, Detail: result.Detail,
		})
	}
	return out
}

func (s *server) listDiagnosticTargets(c *gin.Context) {
	targets, err := s.cfg.Diagnostics.Targets(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"targets": targets})
}

// diagnosticRequest is the only accepted diagnostic body. It carries IDs and
// a fixed kind, never a host, port, URL, path or command.
type diagnosticRequest struct {
	Kind      string `json:"kind"`
	NodeID    string `json:"node_id"`
	InboundID string `json:"inbound_id"`
}

func (s *server) runDiagnostic(c *gin.Context) {
	var req diagnosticRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	kind, err := diagnostic.ParseKind(strings.ToUpper(strings.TrimSpace(req.Kind)))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_KIND", "the diagnostic kind is invalid")
		return
	}
	run, err := s.cfg.Diagnostics.Run(c.Request.Context(), adminID(c), req.NodeID, req.InboundID, kind)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "diagnostic.run", "diagnostic", "", map[string]any{
			"kind": string(kind), "node_id": req.NodeID, "inbound_id": req.InboundID,
			"error_code": "DIAGNOSTIC_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "diagnostic.run", "diagnostic", run.ID, map[string]any{
		"diagnostic_id": run.ID, "kind": string(run.Kind), "node_id": run.NodeID,
		"inbound_id": run.InboundID, "state": string(run.State),
		"duration_ms": run.FinishedAtMs - run.StartedAtMs,
	})
	c.JSON(http.StatusOK, toDiagnosticRunDTO(run))
}

func (s *server) listDiagnostics(c *gin.Context) {
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	runs, err := s.cfg.Diagnostics.History(c.Request.Context(), strings.TrimSpace(c.Query("node_id")), limit)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]diagnosticRunDTO, 0, len(runs))
	for index := range runs {
		out = append(out, toDiagnosticRunDTO(&runs[index]))
	}
	c.JSON(http.StatusOK, gin.H{"diagnostics": out})
}
