package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/deployment"
)

// revisionDTO omits content_path: internal paths are not API data.
type revisionDTO struct {
	ID            string `json:"id"`
	NodeID        string `json:"node_id"`
	Generation    int64  `json:"generation"`
	Kind          string `json:"kind"`
	State         string `json:"state"`
	ContentSHA256 string `json:"content_sha256"`
	CreatedAtMs   int64  `json:"created_at_ms"`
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
