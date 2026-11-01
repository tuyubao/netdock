package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/config"
	"netdock/internal/deployment"
)

// revisionDTO omits content_path: internal paths are not API data.
type revisionDTO struct {
	ID              string              `json:"id"`
	NodeID          string              `json:"node_id"`
	Generation      int64               `json:"generation"`
	Kind            string              `json:"kind"`
	State           string              `json:"state"`
	ContentSHA256   string              `json:"content_sha256"`
	CreatedAtMs     int64               `json:"created_at_ms"`
	ContentVerified *bool               `json:"content_verified,omitempty"`
	Summary         *revisionSummaryDTO `json:"summary,omitempty"`
	SummaryError    string              `json:"summary_error,omitempty"`
}

type revisionSummaryInboundDTO struct {
	Tag           string `json:"tag"`
	Protocol      string `json:"protocol"`
	ListenAddress string `json:"listen_address,omitempty"`
	Port          uint32 `json:"port"`
	Users         int    `json:"users"`
}

type revisionSummaryDTO struct {
	Inbounds   []revisionSummaryInboundDTO `json:"inbounds"`
	TotalUsers int                         `json:"total_users"`
}

// getDraft returns the current raw draft of a node. It is an authenticated
// read; the draft may contain credentials and is therefore never cached.
func (s *server) getDraft(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	if nodeID == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "node_id is required")
		return
	}
	draft, found, err := s.cfg.Drafts.Get(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return
	}
	if !found {
		writeError(c, http.StatusNotFound, "DRAFT_NOT_FOUND", "the node has no saved draft")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"node_id": draft.NodeID, "content": json.RawMessage(draft.Content),
		"content_sha256": draft.SHA256, "updated_at_ms": draft.UpdatedAtMs,
	})
}

// draftSaveRequest wraps the raw draft. Content must be one JSON object;
// strict decoding still applies to the wrapper.
type draftSaveRequest struct {
	NodeID  string          `json:"node_id"`
	Content json.RawMessage `json:"content"`
}

func (s *server) saveDraft(c *gin.Context) {
	var req draftSaveRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	if len(req.Content) == 0 {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "content is required")
		return
	}
	adminID := ""
	if session, ok := auth.SessionFrom(c); ok && session != nil {
		adminID = session.AdminID
	}
	draft, err := s.cfg.Drafts.Save(c.Request.Context(), req.NodeID, []byte(req.Content), adminID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "config.draft.save", "config_draft", req.NodeID, map[string]any{
			"node_id": req.NodeID, "error_code": "DRAFT_SAVE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "config.draft.save", "config_draft", draft.NodeID, map[string]any{
		"node_id": draft.NodeID, "content_sha256": draft.SHA256, "size_bytes": len(draft.Content),
	})
	c.JSON(http.StatusOK, gin.H{
		"node_id": draft.NodeID, "content_sha256": draft.SHA256, "updated_at_ms": draft.UpdatedAtMs,
	})
}

// draftValidateRequest is the only accepted validation body.
type draftValidateRequest struct {
	NodeID string `json:"node_id"`
}

func (s *server) validateDraft(c *gin.Context) {
	var req draftValidateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	report, err := s.cfg.Drafts.Validate(c.Request.Context(), req.NodeID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "config.draft.validate", "config_draft", req.NodeID, map[string]any{
			"node_id": req.NodeID, "error_code": "VALIDATION_UNAVAILABLE",
		})
		mapError(c, err)
		return
	}
	errors := report.Errors
	if errors == nil {
		errors = []string{}
	}
	s.audit(c, nil, audit.OutcomeSuccess, "config.draft.validate", "config_draft", req.NodeID, map[string]any{
		"node_id": req.NodeID, "result": boolResult(report.Valid),
		"content_sha256": report.ContentSHA256, "count": len(errors),
	})
	c.JSON(http.StatusOK, gin.H{
		"valid": report.Valid, "semantic_valid": report.SemanticValid,
		"pinned_checked": report.PinnedChecked, "errors": errors,
		"validator": report.Validator, "binary_sha256": report.BinarySHA256,
		"content_sha256": report.ContentSHA256,
	})
}

func boolResult(valid bool) string {
	if valid {
		return "VALID"
	}
	return "INVALID"
}

// getRevision returns revision metadata and a credential-free content
// summary. It never returns content_path or raw content.
func (s *server) getRevision(c *gin.Context) {
	revision, err := s.cfg.Store.FindRevision(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	s.respondRevision(c, revision)
}

func (s *server) respondRevision(c *gin.Context, revision *config.Revision) {
	dto := revisionDTO{
		ID: revision.ID, NodeID: revision.NodeID, Generation: revision.Generation,
		Kind: string(revision.Kind), State: string(revision.State),
		ContentSHA256: revision.ContentSHA256, CreatedAtMs: revision.CreatedAtMs,
	}
	verified := false
	summary, summarizeErr := s.cfg.Store.SummarizeRevision(c.Request.Context(), revision)
	if summarizeErr != nil {
		dto.SummaryError = "the revision content is unavailable or does not match its recorded digest"
	} else {
		verified = true
		summaryDTO := &revisionSummaryDTO{TotalUsers: summary.TotalUsers}
		for _, inbound := range summary.Inbounds {
			summaryDTO.Inbounds = append(summaryDTO.Inbounds, revisionSummaryInboundDTO{
				Tag: inbound.Tag, Protocol: inbound.Protocol,
				ListenAddress: inbound.ListenAddress, Port: inbound.Port, Users: inbound.Users,
			})
		}
		dto.Summary = summaryDTO
	}
	dto.ContentVerified = &verified
	c.JSON(http.StatusOK, dto)
}

func (s *server) listRevisions(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	if nodeID == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "node_id is required")
		return
	}
	kind := config.Kind(strings.ToUpper(strings.TrimSpace(c.Query("kind"))))
	if kind != "" && kind != config.KindDraft && kind != config.KindRecovery && kind != config.KindRelease {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the revision kind is invalid")
		return
	}
	revisions, err := s.cfg.Store.ListRevisions(c.Request.Context(), nodeID, kind, 50)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]revisionDTO, 0, len(revisions))
	for _, revision := range revisions {
		out = append(out, revisionDTO{
			ID: revision.ID, NodeID: revision.NodeID, Generation: revision.Generation,
			Kind: string(revision.Kind), State: string(revision.State),
			ContentSHA256: revision.ContentSHA256, CreatedAtMs: revision.CreatedAtMs,
		})
	}
	c.JSON(http.StatusOK, gin.H{"revisions": out})
}

// deployRequest is the only accepted deployment body. A request can never
// carry a candidate file, a unit, a command, or a path.
type deployRequest struct {
	NodeID             string `json:"node_id"`
	ExpectedActiveHash string `json:"expected_active_hash"`
}

func (s *server) deployConfig(c *gin.Context) {
	var req deployRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	dep, err := s.cfg.Deployer.Publish(c.Request.Context(), deployment.Request{
		NodeID: req.NodeID, ExpectedActiveHash: req.ExpectedActiveHash,
		RequestID: requestID(c),
	})
	if err != nil {
		if dep != nil {
			// The in-memory deployment carries the terminal state but not
			// the persisted error code. Reload it so the 409 and the audit
			// explain the failure (REJECTED, ROLLED_BACK, DEGRADED).
			if persisted, findErr := s.cfg.DeploymentQuery.Find(c.Request.Context(), dep.ID); findErr == nil {
				dep = persisted
			}
		}
		s.audit(c, nil, audit.OutcomeFailure, "config.deploy", "deployment", deploymentID(dep), map[string]any{
			"node_id": req.NodeID, "error_code": deploymentCode(dep), "result": deploymentState(dep),
		})
		if dep != nil {
			c.JSON(http.StatusConflict, toDeploymentDTO(dep))
			return
		}
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "config.deploy", "deployment", dep.ID, map[string]any{
		"node_id": dep.NodeID, "result": string(dep.State),
	})
	c.JSON(http.StatusOK, toDeploymentDTO(dep))
}

// rollbackRequest is the only accepted rollback body.
type rollbackRequest struct {
	NodeID             string `json:"node_id"`
	RevisionID         string `json:"revision_id"`
	ExpectedActiveHash string `json:"expected_active_hash"`
}

func (s *server) rollbackConfig(c *gin.Context) {
	var req rollbackRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	dep, err := s.cfg.Rollbacker.Rollback(c.Request.Context(), deployment.RollbackRequest{
		NodeID: req.NodeID, RevisionID: req.RevisionID,
		ExpectedActiveHash: req.ExpectedActiveHash, RequestID: requestID(c),
	})
	if err != nil {
		if dep != nil {
			if persisted, findErr := s.cfg.DeploymentQuery.Find(c.Request.Context(), dep.ID); findErr == nil {
				dep = persisted
			}
		}
		s.audit(c, nil, audit.OutcomeFailure, "config.rollback", "deployment", deploymentID(dep), map[string]any{
			"node_id": req.NodeID, "revision_id": req.RevisionID,
			"error_code": deploymentCode(dep), "result": deploymentState(dep),
		})
		if dep != nil {
			c.JSON(http.StatusConflict, toDeploymentDTO(dep))
			return
		}
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "config.rollback", "deployment", dep.ID, map[string]any{
		"node_id": dep.NodeID, "revision_id": dep.CandidateRevisionID,
		"result": string(dep.State),
	})
	c.JSON(http.StatusOK, toDeploymentDTO(dep))
}

func (s *server) listDeployments(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	if nodeID == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "node_id is required")
		return
	}
	deployments, err := s.cfg.DeploymentQuery.ListDeployments(c.Request.Context(), nodeID, 50)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]deploymentDTO, 0, len(deployments))
	for index := range deployments {
		out = append(out, toDeploymentDTO(&deployments[index]))
	}
	c.JSON(http.StatusOK, gin.H{"deployments": out})
}

// deploymentDTO is the truthful deployment representation. It never carries
// candidate content or the active file path.
type deploymentDTO struct {
	ID                  string `json:"id"`
	NodeID              string `json:"node_id"`
	CandidateRevisionID string `json:"candidate_revision_id"`
	PreviousRevisionID  string `json:"previous_revision_id,omitempty"`
	State               string `json:"state"`
	FencingToken        int64  `json:"fencing_token"`
	StartedAtMs         int64  `json:"started_at_ms"`
	FinishedAtMs        *int64 `json:"finished_at_ms,omitempty"`
	ErrorCode           string `json:"error_code,omitempty"`
}

func toDeploymentDTO(dep *deployment.Deployment) deploymentDTO {
	if dep == nil {
		return deploymentDTO{}
	}
	return deploymentDTO{
		ID: dep.ID, NodeID: dep.NodeID, CandidateRevisionID: dep.CandidateRevisionID,
		PreviousRevisionID: dep.PreviousRevisionID, State: string(dep.State),
		FencingToken: dep.FencingToken, StartedAtMs: dep.StartedAtMs,
		FinishedAtMs: dep.FinishedAtMs, ErrorCode: dep.ErrorCode,
	}
}

func deploymentID(dep *deployment.Deployment) string {
	if dep == nil {
		return ""
	}
	return dep.ID
}

func deploymentState(dep *deployment.Deployment) string {
	if dep == nil {
		return ""
	}
	return string(dep.State)
}

func deploymentCode(dep *deployment.Deployment) string {
	if dep == nil {
		return "DEPLOY_FAILED"
	}
	return dep.ErrorCode
}
