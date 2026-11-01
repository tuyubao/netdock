package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/core"
	"netdock/internal/user"
)

// credentialDTO is the redacted credential representation.
type credentialDTO struct {
	ID              string `json:"id"`
	InboundID       string `json:"inbound_id"`
	Protocol        string `json:"protocol"`
	RuntimeKey      string `json:"runtime_key"`
	DesiredPresent  bool   `json:"desired_present"`
	SyncState       string `json:"sync_state"`
	StoredSyncState string `json:"stored_sync_state,omitempty"`
	Verified        string `json:"credential_verified"`
	ObservedPresent *bool  `json:"observed_present"`
	Generation      int64  `json:"generation"`
}

// userDTO is the redacted user representation.
type userDTO struct {
	ID                string          `json:"id"`
	DisplayName       string          `json:"display_name"`
	Status            string          `json:"status"`
	ExpiresAtMs       *int64          `json:"expires_at_ms,omitempty"`
	TrafficLimitBytes *int64          `json:"traffic_limit_bytes,omitempty"`
	ExpiryAction      string          `json:"expiry_action"`
	QuotaAction       string          `json:"quota_action"`
	CreatedAtMs       int64           `json:"created_at_ms"`
	UpdatedAtMs       int64           `json:"updated_at_ms"`
	Credentials       []credentialDTO `json:"credentials"`
}

func (s *server) listUsers(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	view, err := s.cfg.UserQuery.ListUsers(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return
	}
	ready, reason := s.cfg.Readiness.Ready(c.Request.Context())
	if s.cfg.AgentRuntime != nil && nodeID != "" {
		ready, reason = s.cfg.AgentRuntime.Ready(c.Request.Context(), nodeID)
	}
	users := make([]userDTO, 0, len(view))
	for _, item := range view {
		dto := userDTO{
			ID: item.ID, DisplayName: item.DisplayName, Status: item.Status,
			ExpiresAtMs: item.ExpiresAtMs, TrafficLimitBytes: item.TrafficLimitBytes,
			ExpiryAction: item.ExpiryAction, QuotaAction: item.QuotaAction,
			CreatedAtMs: item.CreatedAtMs, UpdatedAtMs: item.UpdatedAtMs,
		}
		for _, cred := range item.Credentials {
			credential := credentialDTO{
				ID: cred.ID, InboundID: cred.InboundID, Protocol: string(cred.Protocol),
				RuntimeKey: cred.RuntimeKey, DesiredPresent: cred.DesiredPresent,
				SyncState:       string(cred.SyncState),
				Verified:        string(cred.Verified),
				ObservedPresent: cred.ObservedPresent,
				Generation:      cred.Generation,
			}
			if cred.Verified == "" {
				credential.Verified = string(user.VerifiedUnknown)
			}
			if !ready && cred.SyncState == user.SyncInSync {
				// Without a fresh authoritative runtime observation the API
				// must never report IN_SYNC. The stored value is preserved
				// separately for diagnostics.
				credential.SyncState = "UNKNOWN"
				credential.StoredSyncState = string(cred.SyncState)
			}
			dto.Credentials = append(dto.Credentials, credential)
		}
		users = append(users, dto)
	}
	c.JSON(http.StatusOK, gin.H{
		"runtime_available": ready,
		"readiness_reason":  reason,
		"users":             users,
	})
}

// createUserRequest is the only accepted user creation body.
type createUserRequest struct {
	NodeID      string `json:"node_id"`
	InboundID   string `json:"inbound_id"`
	DisplayName string `json:"display_name"`
	Protocol    string `json:"protocol"`
	Secret      string `json:"secret"`
}

func (s *server) createUser(c *gin.Context) {
	var req createUserRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	idempotencyKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if idempotencyKey == "" {
		writeError(c, http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "the Idempotency-Key header is required")
		return
	}
	operation, err := s.cfg.Users.Create(c.Request.Context(), user.CreateRequest{
		NodeID: req.NodeID, InboundID: req.InboundID, DisplayName: req.DisplayName,
		Protocol: core.Protocol(strings.ToUpper(req.Protocol)), Secret: req.Secret,
		IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "user.create", "user", "", map[string]any{
			"node_id": req.NodeID, "idempotency_key": idempotencyKey, "error_code": "CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "user.create", "user", "", map[string]any{
		"node_id": req.NodeID, "idempotency_key": idempotencyKey,
	})
	c.JSON(http.StatusCreated, toOperationDTO(operation))
}

func (s *server) suspendUser(c *gin.Context) {
	s.userPresenceAction(c, "user.suspend", func(userID string) ([]*user.Operation, error) {
		return s.cfg.Users.Suspend(c.Request.Context(), userID)
	})
}

func (s *server) resumeUser(c *gin.Context) {
	s.userPresenceAction(c, "user.resume", func(userID string) ([]*user.Operation, error) {
		return s.cfg.Users.Resume(c.Request.Context(), userID)
	})
}

// revokeRequest is the optional revoke body.
type revokeRequest struct {
	Mode string `json:"mode"`
}

func (s *server) revokeUser(c *gin.Context) {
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
	userID := c.Param("id")
	operations, err := s.cfg.Users.Revoke(c.Request.Context(), userID, mode)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "user.revoke", "user", userID, map[string]any{
			"user_id": userID, "error_code": "REVOKE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "user.revoke", "user", userID, map[string]any{"user_id": userID})
	c.JSON(http.StatusAccepted, gin.H{"operations": operationsDTO(operations)})
}

// rotateRequest is the only accepted rotate body.
type rotateRequest struct {
	Secret string `json:"secret"`
}

func (s *server) rotateUser(c *gin.Context) {
	var req rotateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	userID := c.Param("id")
	operations, err := s.cfg.Users.Rotate(c.Request.Context(), userID, req.Secret)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "user.rotate", "user", userID, map[string]any{
			"user_id": userID, "error_code": "ROTATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "user.rotate", "user", userID, map[string]any{"user_id": userID})
	c.JSON(http.StatusAccepted, gin.H{"operations": operationsDTO(operations)})
}

func (s *server) userPresenceAction(c *gin.Context, action string, fn func(string) ([]*user.Operation, error)) {
	userID := c.Param("id")
	operations, err := fn(userID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, action, "user", userID, map[string]any{
			"user_id": userID, "error_code": "ACTION_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, action, "user", userID, map[string]any{"user_id": userID})
	c.JSON(http.StatusAccepted, gin.H{"operations": operationsDTO(operations)})
}

// operationDTO is the redacted operation representation.
type operationDTO struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	State            string `json:"state"`
	TargetGeneration int64  `json:"target_generation"`
	Attempts         int    `json:"attempts"`
	ErrorCode        string `json:"error_code,omitempty"`
}

func toOperationDTO(op *user.Operation) operationDTO {
	if op == nil {
		return operationDTO{}
	}
	return operationDTO{
		ID: op.ID, Kind: string(op.Kind), State: string(op.State),
		TargetGeneration: op.TargetGeneration, Attempts: op.Attempts,
		ErrorCode: op.ErrorCode,
	}
}

func operationsDTO(ops []*user.Operation) []operationDTO {
	out := make([]operationDTO, 0, len(ops))
	for _, op := range ops {
		out = append(out, toOperationDTO(op))
	}
	return out
}
