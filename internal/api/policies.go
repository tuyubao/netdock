package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/policy"
)

// policyActionDTO is one persisted policy trigger.
type policyActionDTO struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	TriggerKey   string `json:"trigger_key"`
	Action       string `json:"action"`
	State        string `json:"state"`
	UsageCycleID string `json:"usage_cycle_id,omitempty"`
	Attempts     int    `json:"attempts"`
	ErrorCode    string `json:"error_code,omitempty"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	UpdatedAtMs  int64  `json:"updated_at_ms"`
}

func toPolicyActionDTO(action *policy.ActionRecord) *policyActionDTO {
	if action == nil {
		return nil
	}
	return &policyActionDTO{
		ID: action.ID, Kind: action.Kind, TriggerKey: action.TriggerKey,
		Action: string(action.Action), State: action.State,
		UsageCycleID: action.UsageCycleID, Attempts: action.Attempts,
		ErrorCode: action.ErrorCode, CreatedAtMs: action.CreatedAtMs,
		UpdatedAtMs: action.UpdatedAtMs,
	}
}

// policyStatusDTO is the truthful evaluated policy state. It never contains a
// credential or an estimated byte count.
type policyStatusDTO struct {
	UserID            string           `json:"user_id"`
	DisplayName       string           `json:"display_name"`
	UserStatus        string           `json:"user_status"`
	ExpiresAtMs       *int64           `json:"expires_at_ms,omitempty"`
	TrafficLimitBytes *int64           `json:"traffic_limit_bytes,omitempty"`
	ExpiryAction      string           `json:"expiry_action"`
	QuotaAction       string           `json:"quota_action"`
	ExpiryState       string           `json:"expiry_state"`
	QuotaState        string           `json:"quota_state"`
	UsedBytes         int64            `json:"used_bytes"`
	CycleID           string           `json:"cycle_id,omitempty"`
	CycleStartsAtMs   int64            `json:"cycle_starts_at_ms"`
	GapCount          int              `json:"gap_count"`
	Integrity         string           `json:"integrity"`
	LastAction        *policyActionDTO `json:"last_action,omitempty"`
}

func toPolicyStatusDTO(status *policy.Status) policyStatusDTO {
	return policyStatusDTO{
		UserID: status.UserID, DisplayName: status.DisplayName,
		UserStatus: status.UserStatus, ExpiresAtMs: status.ExpiresAtMs,
		TrafficLimitBytes: status.TrafficLimitBytes,
		ExpiryAction:      string(status.ExpiryAction), QuotaAction: string(status.QuotaAction),
		ExpiryState: status.ExpiryState, QuotaState: status.QuotaState,
		UsedBytes: status.UsedBytes, CycleID: status.CycleID,
		CycleStartsAtMs: status.CycleStartsAtMs, GapCount: status.GapCount,
		Integrity: status.Integrity, LastAction: toPolicyActionDTO(status.LastAction),
	}
}

func (s *server) listPolicies(c *gin.Context) {
	userID := strings.TrimSpace(c.Query("user_id"))
	if userID != "" {
		status, err := s.cfg.Policies.Evaluate(c.Request.Context(), userID)
		if err != nil {
			mapError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"policies": []policyStatusDTO{toPolicyStatusDTO(status)}})
		return
	}
	statuses, err := s.cfg.Policies.List(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]policyStatusDTO, 0, len(statuses))
	for index := range statuses {
		out = append(out, toPolicyStatusDTO(&statuses[index]))
	}
	c.JSON(http.StatusOK, gin.H{"policies": out})
}

func (s *server) listPolicyActions(c *gin.Context) {
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	actions, err := s.cfg.Policies.Actions(c.Request.Context(), c.Param("user_id"), limit)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]policyActionDTO, 0, len(actions))
	for index := range actions {
		out = append(out, *toPolicyActionDTO(&actions[index]))
	}
	c.JSON(http.StatusOK, gin.H{"actions": out})
}

// policyUpdateRequest is the only accepted policy patch. Clearing a nullable
// value uses an explicit boolean so an omitted field can never erase it.
type policyUpdateRequest struct {
	ExpiryAction      *string `json:"expiry_action"`
	QuotaAction       *string `json:"quota_action"`
	ExpiresAtMs       *int64  `json:"expires_at_ms"`
	ClearExpiry       bool    `json:"clear_expiry"`
	TrafficLimitBytes *int64  `json:"traffic_limit_bytes"`
	ClearLimit        bool    `json:"clear_limit"`
}

func (s *server) updateUserPolicy(c *gin.Context) {
	var req policyUpdateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	if req.ExpiryAction == nil && req.QuotaAction == nil && req.ExpiresAtMs == nil &&
		!req.ClearExpiry && req.TrafficLimitBytes == nil && !req.ClearLimit {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "at least one policy field must be provided")
		return
	}
	userID := c.Param("id")
	old, oldErr := s.cfg.Policies.Evaluate(c.Request.Context(), userID)
	update := policy.PolicyUpdate{
		ExpiresAtMs: req.ExpiresAtMs, ClearExpiry: req.ClearExpiry,
		TrafficLimitBytes: req.TrafficLimitBytes, ClearLimit: req.ClearLimit,
	}
	if req.ExpiryAction != nil {
		action := policy.Action(strings.ToUpper(strings.TrimSpace(*req.ExpiryAction)))
		update.ExpiryAction = &action
	}
	if req.QuotaAction != nil {
		action := policy.Action(strings.ToUpper(strings.TrimSpace(*req.QuotaAction)))
		update.QuotaAction = &action
	}
	status, err := s.cfg.Policies.UpdatePolicy(c.Request.Context(), userID, update)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "user.policy.update", "user", userID, map[string]any{
			"user_id": userID, "error_code": "POLICY_UPDATE_FAILED",
		})
		mapError(c, err)
		return
	}
	details := map[string]any{"user_id": userID,
		"expiry_action": string(status.ExpiryAction), "quota_action": string(status.QuotaAction),
		"expires_at_ms":       nullableInt64(status.ExpiresAtMs),
		"traffic_limit_bytes": nullableInt64(status.TrafficLimitBytes),
	}
	if oldErr == nil && old != nil {
		details["old_expiry_action"] = string(old.ExpiryAction)
		details["old_quota_action"] = string(old.QuotaAction)
		details["old_expires_at_ms"] = nullableInt64(old.ExpiresAtMs)
		details["old_traffic_limit_bytes"] = nullableInt64(old.TrafficLimitBytes)
	}
	s.audit(c, nil, audit.OutcomeSuccess, "user.policy.update", "user", userID, details)
	c.JSON(http.StatusOK, toPolicyStatusDTO(status))
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
