package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/diagnostic"
)

type remoteAcceptedDTO struct {
	DeploymentID string `json:"deployment_id,omitempty"`
	CommandID    string `json:"command_id"`
	Generation   int64  `json:"generation,omitempty"`
	State        string `json:"state"`
}

func (s *server) remoteRestart(c *gin.Context) {
	nodeID := c.Param("node_id")
	command, err := s.cfg.Remote.Restart(c.Request.Context(), nodeID, "operator")
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "remote.restart", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "REMOTE_RESTART_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "remote.restart", "node", nodeID, map[string]any{
		"node_id": nodeID, "command_id": command.ID, "command_type": string(command.Type),
	})
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{CommandID: command.ID, State: string(command.State)})
}

func (s *server) remoteObserve(c *gin.Context) {
	nodeID := c.Param("node_id")
	command, err := s.cfg.Remote.Observe(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{CommandID: command.ID, State: string(command.State)})
}

func (s *server) remoteReconcile(c *gin.Context) {
	nodeID := c.Param("node_id")
	command, err := s.cfg.Remote.ReconcileNow(c.Request.Context(), nodeID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "remote.reconcile", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "REMOTE_RECONCILE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "remote.reconcile", "node", nodeID, map[string]any{
		"node_id": nodeID, "command_id": command.ID, "command_type": string(command.Type),
	})
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{CommandID: command.ID, State: string(command.State)})
}

type remoteDeployRequest struct {
	ExpectedActiveHash string `json:"expected_active_hash"`
}

func (s *server) remoteDeploy(c *gin.Context) {
	var req remoteDeployRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	nodeID := c.Param("node_id")
	deployment, err := s.cfg.Remote.Deploy(c.Request.Context(), nodeID, req.ExpectedActiveHash, adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "remote.deploy", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "REMOTE_DEPLOY_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "remote.deploy", "deployment", deployment.DeploymentID, map[string]any{
		"node_id": nodeID, "deployment_id": deployment.DeploymentID,
		"command_id": deployment.CommandID, "generation": deployment.Generation,
	})
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{
		DeploymentID: deployment.DeploymentID, CommandID: deployment.CommandID,
		Generation: deployment.Generation, State: deployment.State,
	})
}

type remoteRollbackRequest struct {
	RevisionID         string `json:"revision_id"`
	ExpectedActiveHash string `json:"expected_active_hash"`
}

func (s *server) remoteRollback(c *gin.Context) {
	var req remoteRollbackRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	nodeID := c.Param("node_id")
	deployment, err := s.cfg.Remote.Rollback(c.Request.Context(), nodeID, req.RevisionID, req.ExpectedActiveHash)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "remote.rollback", "node", nodeID, map[string]any{
			"node_id": nodeID, "revision_id": req.RevisionID, "error_code": "REMOTE_ROLLBACK_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "remote.rollback", "deployment", deployment.DeploymentID, map[string]any{
		"node_id": nodeID, "deployment_id": deployment.DeploymentID,
		"command_id": deployment.CommandID, "revision_id": req.RevisionID,
	})
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{
		DeploymentID: deployment.DeploymentID, CommandID: deployment.CommandID,
		Generation: deployment.Generation, State: deployment.State,
	})
}

type remoteDiagnosticRequest struct {
	Kind      string `json:"kind"`
	InboundID string `json:"inbound_id"`
}

func (s *server) remoteDiagnostic(c *gin.Context) {
	var req remoteDiagnosticRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	kind, err := diagnostic.ParseKind(strings.ToUpper(strings.TrimSpace(req.Kind)))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_KIND", "the diagnostic kind is invalid")
		return
	}
	nodeID := c.Param("node_id")
	command, err := s.cfg.Remote.Diagnostic(c.Request.Context(), nodeID, req.InboundID, string(kind))
	if err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "remote.diagnostic", "node", nodeID, map[string]any{
		"node_id": nodeID, "command_id": command.ID, "kind": string(kind),
	})
	c.JSON(http.StatusAccepted, remoteAcceptedDTO{CommandID: command.ID, State: string(command.State)})
}

func (s *server) listRemoteDeployments(c *gin.Context) {
	nodeID := c.Param("node_id")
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
