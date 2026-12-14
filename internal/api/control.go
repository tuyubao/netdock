package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/control"
)

type controlNodeDTO struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	CoreType           string          `json:"core_type"`
	AdvertisedHost     string          `json:"advertised_host,omitempty"`
	DesiredGeneration  int64           `json:"desired_generation"`
	ObservedGeneration int64           `json:"observed_generation"`
	Status             string          `json:"status"`
	AgentManaged       bool            `json:"agent_managed"`
	AgentStatus        string          `json:"agent_status"`
	AgentVersion       string          `json:"agent_version,omitempty"`
	Capabilities       json.RawMessage `json:"capabilities,omitempty"`
	LastSeenAtMs       *int64          `json:"last_seen_at_ms,omitempty"`
	CreatedAtMs        int64           `json:"created_at_ms"`
	UpdatedAtMs        int64           `json:"updated_at_ms"`
}

func toControlNodeDTO(node control.Node) controlNodeDTO {
	dto := controlNodeDTO{
		ID: node.ID, Name: node.Name, CoreType: node.CoreType,
		AdvertisedHost:    node.AdvertisedHost,
		DesiredGeneration: node.DesiredGeneration, ObservedGeneration: node.ObservedGeneration,
		Status: node.Status, AgentManaged: node.AgentManaged, AgentStatus: node.AgentStatus,
		AgentVersion: node.AgentVersion, LastSeenAtMs: node.LastSeenAtMs,
		CreatedAtMs: node.CreatedAtMs, UpdatedAtMs: node.UpdatedAtMs,
	}
	if json.Valid([]byte(node.CapabilitiesJSON)) {
		dto.Capabilities = json.RawMessage(node.CapabilitiesJSON)
	}
	return dto
}

func (s *server) listControlNodes(c *gin.Context) {
	nodes, err := s.cfg.ControlNodes.List(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]controlNodeDTO, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, toControlNodeDTO(node))
	}
	c.JSON(http.StatusOK, gin.H{"control_mode": s.cfg.ControlMode, "management_node_id": s.cfg.ManagementNodeID, "nodes": out})
}

type controlNodeCreateRequest struct {
	Name           string `json:"name"`
	AdvertisedHost string `json:"advertised_host"`
}

func (s *server) createControlNode(c *gin.Context) {
	var req controlNodeCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	node, err := s.cfg.ControlNodes.Create(c.Request.Context(), req.Name, req.AdvertisedHost)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "node.create", "node", "", map[string]any{
			"error_code": "NODE_CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "node.create", "node", node.ID, map[string]any{
		"node_id": node.ID, "advertised_host": node.AdvertisedHost,
	})
	c.JSON(http.StatusCreated, toControlNodeDTO(*node))
}

type controlNodeUpdateRequest struct {
	Name                *string `json:"name"`
	AdvertisedHost      *string `json:"advertised_host"`
	ClearAdvertisedHost bool    `json:"clear_advertised_host"`
}

func (s *server) updateControlNode(c *gin.Context) {
	var req controlNodeUpdateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	nodeID := c.Param("node_id")
	node, err := s.cfg.ControlNodes.Update(c.Request.Context(), nodeID, control.NodeUpdate{
		Name: req.Name, AdvertisedHost: req.AdvertisedHost,
		ClearAdvertisedHost: req.ClearAdvertisedHost,
	})
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "node.update", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "NODE_UPDATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "node.update", "node", node.ID, map[string]any{
		"node_id": node.ID, "advertised_host": node.AdvertisedHost,
	})
	c.JSON(http.StatusOK, toControlNodeDTO(*node))
}

func (s *server) deleteControlNode(c *gin.Context) {
	nodeID := c.Param("node_id")
	if err := s.cfg.ControlNodes.Delete(c.Request.Context(), nodeID); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "node.delete", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "NODE_DELETE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "node.delete", "node", nodeID, map[string]any{
		"node_id": nodeID,
	})
	c.Status(http.StatusNoContent)
}

type enrollmentTokenDTO struct {
	ID          string `json:"id"`
	NodeID      string `json:"node_id"`
	Label       string `json:"label"`
	CreatedAtMs int64  `json:"created_at_ms"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	UsedAtMs    *int64 `json:"used_at_ms,omitempty"`
	RevokedAtMs *int64 `json:"revoked_at_ms,omitempty"`
}

func toEnrollmentTokenDTO(token control.EnrollmentToken) enrollmentTokenDTO {
	return enrollmentTokenDTO{
		ID: token.ID, NodeID: token.NodeID, Label: token.Label,
		CreatedAtMs: token.CreatedAtMs, ExpiresAtMs: token.ExpiresAtMs,
		UsedAtMs: token.UsedAtMs, RevokedAtMs: token.RevokedAtMs,
	}
}

type enrollmentCreateRequest struct {
	Label      string `json:"label"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

func (s *server) createEnrollmentToken(c *gin.Context) {
	var req enrollmentCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	token, plaintext, err := s.cfg.ControlEnrollment.CreateToken(c.Request.Context(),
		c.Param("node_id"), req.Label, ttl, adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "agent.enrollment.create", "node", c.Param("node_id"), map[string]any{
			"node_id": c.Param("node_id"), "error_code": "ENROLLMENT_CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "agent.enrollment.create", "enrollment", token.ID, map[string]any{
		"node_id": token.NodeID, "label": token.Label,
	})
	c.JSON(http.StatusCreated, gin.H{
		"enrollment":    toEnrollmentTokenDTO(*token),
		"token":         plaintext,
		"expires_at_ms": token.ExpiresAtMs,
	})
}

func (s *server) listEnrollmentTokens(c *gin.Context) {
	tokens, err := s.cfg.ControlEnrollment.ListTokens(c.Request.Context(), c.Param("node_id"))
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]enrollmentTokenDTO, 0, len(tokens))
	for _, token := range tokens {
		out = append(out, toEnrollmentTokenDTO(token))
	}
	c.JSON(http.StatusOK, gin.H{"enrollments": out})
}

func (s *server) revokeEnrollmentToken(c *gin.Context) {
	tokenID := c.Param("token_id")
	if err := s.cfg.ControlEnrollment.RevokeToken(c.Request.Context(), tokenID); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "agent.enrollment.revoke", "enrollment", tokenID, map[string]any{
			"enrollment_id": tokenID, "error_code": "ENROLLMENT_REVOKE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "agent.enrollment.revoke", "enrollment", tokenID, map[string]any{
		"enrollment_id": tokenID,
	})
	c.Status(http.StatusNoContent)
}

type certificateDTO struct {
	ID           string `json:"id"`
	NodeID       string `json:"node_id"`
	Serial       string `json:"serial"`
	SubjectURI   string `json:"subject_uri"`
	NotBeforeMs  int64  `json:"not_before_ms"`
	NotAfterMs   int64  `json:"not_after_ms"`
	IssuedAtMs   int64  `json:"issued_at_ms"`
	RevokedAtMs  *int64 `json:"revoked_at_ms,omitempty"`
	RevokeReason string `json:"revoke_reason,omitempty"`
	SupersededBy string `json:"superseded_by,omitempty"`
}

func (s *server) listAgentCertificates(c *gin.Context) {
	certificates, err := s.cfg.ControlEnrollment.ListCertificates(c.Request.Context(), c.Param("node_id"))
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]certificateDTO, 0, len(certificates))
	for _, cert := range certificates {
		out = append(out, certificateDTO{
			ID: cert.ID, NodeID: cert.NodeID, Serial: cert.Serial,
			SubjectURI: cert.SubjectURI, NotBeforeMs: cert.NotBeforeMs,
			NotAfterMs: cert.NotAfterMs, IssuedAtMs: cert.IssuedAtMs,
			RevokedAtMs: cert.RevokedAtMs, RevokeReason: cert.RevokeReason,
			SupersededBy: cert.SupersededBy,
		})
	}
	c.JSON(http.StatusOK, gin.H{"certificates": out})
}

func (s *server) revokeAgentCertificate(c *gin.Context) {
	nodeID, serial := c.Param("node_id"), c.Param("serial")
	if err := s.cfg.ControlEnrollment.RevokeSerial(c.Request.Context(), nodeID, strings.ToLower(serial), "owner revoked"); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "agent.certificate.revoke", "node", nodeID, map[string]any{
			"node_id": nodeID, "serial": serial, "error_code": "CERTIFICATE_REVOKE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "agent.certificate.revoke", "node", nodeID, map[string]any{
		"node_id": nodeID, "serial": serial,
	})
	c.Status(http.StatusNoContent)
}

type commandDTO struct {
	ID           string `json:"id"`
	NodeID       string `json:"node_id"`
	Type         string `json:"type"`
	Generation   int64  `json:"generation"`
	FencingToken int64  `json:"fencing_token"`
	DeadlineMs   int64  `json:"deadline_ms"`
	State        string `json:"state"`
	Attempts     int    `json:"attempts"`
	ErrorCode    string `json:"error_code,omitempty"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	UpdatedAtMs  int64  `json:"updated_at_ms"`
	FinishedAtMs *int64 `json:"finished_at_ms,omitempty"`
}

func toCommandDTO(command control.Command) commandDTO {
	return commandDTO{
		ID: command.ID, NodeID: command.NodeID, Type: string(command.Type),
		Generation: command.Generation, FencingToken: command.FencingToken,
		DeadlineMs: command.DeadlineMs, State: string(command.State),
		Attempts: command.Attempts, ErrorCode: command.ErrorCode,
		CreatedAtMs: command.CreatedAtMs, UpdatedAtMs: command.UpdatedAtMs,
		FinishedAtMs: command.FinishedAtMs,
	}
}

func (s *server) listAgentCommands(c *gin.Context) {
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	commands, err := s.cfg.Commands.List(c.Request.Context(), c.Param("node_id"),
		strings.TrimSpace(c.Query("state")), limit)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]commandDTO, 0, len(commands))
	for _, command := range commands {
		out = append(out, toCommandDTO(command))
	}
	c.JSON(http.StatusOK, gin.H{"commands": out})
}
