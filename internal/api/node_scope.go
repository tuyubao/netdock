package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/agentproto"
	"netdock/internal/audit"
	"netdock/internal/core"
	"netdock/internal/user"
)

// scopeNodeQuery injects the path node into the existing node_id query used by
// the read handlers, so a v2 read can never silently fall back to another
// node.
func scopeNodeQuery() gin.HandlerFunc {
	return func(c *gin.Context) {
		query := c.Request.URL.Query()
		query.Set("node_id", c.Param("node_id"))
		c.Request.URL.RawQuery = query.Encode()
		c.Next()
	}
}

func (s *server) getScopedInbound(c *gin.Context) {
	item, err := s.cfg.InboundQuery.Find(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if item.NodeID != c.Param("node_id") {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the inbound does not belong to this node")
		return
	}
	c.JSON(http.StatusOK, toInboundDTO(*item))
}

func (s *server) createScopedInbound(c *gin.Context) {
	var req inboundCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	nodeID := c.Param("node_id")
	if req.NodeID != "" && req.NodeID != nodeID {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the body node does not match the path")
		return
	}
	req.NodeID = nodeID
	s.createInboundRequest(c, req)
}

func (s *server) updateScopedInbound(c *gin.Context) {
	if !s.scopedInboundExists(c) {
		return
	}
	s.updateInbound(c)
}

func (s *server) deleteScopedInbound(c *gin.Context) {
	if !s.scopedInboundExists(c) {
		return
	}
	s.deleteInbound(c)
}

func (s *server) scopedInboundExists(c *gin.Context) bool {
	item, err := s.cfg.InboundQuery.Find(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return false
	}
	if item.NodeID != c.Param("node_id") {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the inbound does not belong to this node")
		return false
	}
	return true
}

func (s *server) getScopedRevision(c *gin.Context) {
	revision, err := s.cfg.Store.FindRevision(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if revision.NodeID != c.Param("node_id") {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the revision does not belong to this node")
		return
	}
	s.respondRevision(c, revision)
}

func (s *server) nodeStatus(c *gin.Context) {
	nodeID := c.Param("node_id")
	node, err := s.cfg.ControlNodes.Find(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return
	}
	latest, _ := s.cfg.DeploymentQuery.Latest(c.Request.Context(), nodeID)
	openGaps, recent, err := s.cfg.Traffic.GapCounts(c.Request.Context(), nodeID, time.Now().Add(-24*time.Hour).UnixMilli())
	if err != nil {
		mapError(c, err)
		return
	}
	response := gin.H{
		"node":    toControlNodeDTO(*node),
		"traffic": gin.H{"open_gaps": openGaps, "recent_gaps": recent},
		"runtime": gin.H{"known": false},
	}
	if command, commandErr := s.cfg.Commands.LatestSuccessful(c.Request.Context(), nodeID, agentproto.CommandObserveStatus); commandErr != nil {
		mapError(c, commandErr)
		return
	} else if command != nil && len(command.Result) > 0 {
		var observed agentproto.ObserveStatusResult
		if json.Unmarshal(command.Result, &observed) == nil {
			response["runtime"] = gin.H{
				"known": true, "core_observed": observed.CoreObserved,
				"core_running": observed.CoreRunning, "pid": observed.PID,
				"version": observed.Version, "version_verified": observed.VersionVerified,
				"active_config_sha256": observed.ActiveConfigSHA256,
				"observed_at_ms":       observed.ObservedAtMs,
			}
		}
	}
	if latest != nil {
		response["deployment"] = toDeploymentDTO(latest)
	}
	c.JSON(http.StatusOK, response)
}

// nodeScopedUser verifies that the user has a credential on the node.
func (s *server) nodeScopedUser(c *gin.Context, nodeID, userID string) bool {
	users, err := s.cfg.UserQuery.ListUsers(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return false
	}
	for _, item := range users {
		if item.ID == userID {
			return true
		}
	}
	writeError(c, http.StatusNotFound, "NOT_FOUND", "the user does not have a credential on this node")
	return false
}

func (s *server) createNodeScopedUser(c *gin.Context) {
	var req createUserRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	if err := ensureProxyCredential(&req); err != nil {
		mapError(c, err)
		return
	}
	nodeID := c.Param("node_id")
	if req.NodeID != "" && req.NodeID != nodeID {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the body node does not match the path")
		return
	}
	inbound, err := s.cfg.InboundQuery.Find(c.Request.Context(), req.InboundID)
	if err != nil {
		mapError(c, err)
		return
	}
	if inbound.NodeID != nodeID {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the inbound does not belong to this node")
		return
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" {
		writeError(c, http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "the Idempotency-Key header is required")
		return
	}
	operation, err := s.cfg.Users.Create(c.Request.Context(), user.CreateRequest{
		NodeID: nodeID, InboundID: req.InboundID, DisplayName: req.DisplayName,
		Protocol: core.Protocol(strings.ToUpper(req.Protocol)), Secret: req.Secret,
		IdempotencyKey: key,
	})
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "user.create", "user", "", map[string]any{
			"node_id": nodeID, "idempotency_key": key, "error_code": "CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "user.create", "user", "", map[string]any{
		"node_id": nodeID, "idempotency_key": key, "operation_id": operation.ID,
	})
	c.JSON(http.StatusAccepted, gin.H{"operation": toOperationDTO(operation), "node_id": nodeID})
}

func (s *server) nodeScopedUserPresence(c *gin.Context, action string,
	fn func(string) ([]*user.Operation, error)) {
	nodeID, userID := c.Param("node_id"), c.Param("id")
	if !s.nodeScopedUser(c, nodeID, userID) {
		return
	}
	operations, err := fn(userID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, action, "user", userID, map[string]any{
			"node_id": nodeID, "user_id": userID, "error_code": "ACTION_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, action, "user", userID, map[string]any{
		"node_id": nodeID, "user_id": userID,
	})
	c.JSON(http.StatusAccepted, gin.H{"node_id": nodeID, "operations": operationsDTO(operations)})
}

func (s *server) suspendNodeScopedUser(c *gin.Context) {
	s.nodeScopedUserPresence(c, "user.suspend", func(id string) ([]*user.Operation, error) {
		return s.cfg.Users.Suspend(c.Request.Context(), id)
	})
}

func (s *server) resumeNodeScopedUser(c *gin.Context) {
	s.nodeScopedUserPresence(c, "user.resume", func(id string) ([]*user.Operation, error) {
		return s.cfg.Users.Resume(c.Request.Context(), id)
	})
}

func (s *server) revokeNodeScopedUser(c *gin.Context) {
	var req revokeRequest
	if c.Request.ContentLength > 0 {
		if err := decodeJSON(c, &req); err != nil {
			writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
			return
		}
	}
	mode := user.RevokeMode(strings.ToUpper(req.Mode))
	if mode == "" {
		mode = user.RevokeRejectNew
	}
	s.nodeScopedUserPresence(c, "user.revoke", func(id string) ([]*user.Operation, error) {
		return s.cfg.Users.Revoke(c.Request.Context(), id, mode)
	})
}

func (s *server) rotateNodeScopedUser(c *gin.Context) {
	var req rotateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	s.nodeScopedUserPresence(c, "user.rotate", func(id string) ([]*user.Operation, error) {
		return s.cfg.Users.Rotate(c.Request.Context(), id, req.Secret)
	})
}
