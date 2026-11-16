package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/auth"
)

// adminDTO is the redacted administrator representation. It never carries a
// password hash.
type adminDTO struct {
	ID                 string `json:"id"`
	Username           string `json:"username"`
	DisplayName        string `json:"display_name"`
	Role               string `json:"role"`
	MustChangePassword bool   `json:"must_change_password"`
	Disabled           bool   `json:"disabled"`
	CreatedAtMs        int64  `json:"created_at_ms"`
	UpdatedAtMs        int64  `json:"updated_at_ms"`
}

func toAdminDTO(admin *auth.Admin) adminDTO {
	return adminDTO{
		ID: admin.ID, Username: admin.Username, DisplayName: admin.DisplayName, Role: string(admin.Role), MustChangePassword: admin.MustChangePassword,
		Disabled: admin.DisabledAtMs != nil, CreatedAtMs: admin.CreatedAtMs,
		UpdatedAtMs: admin.UpdatedAtMs,
	}
}

func (s *server) listAdmins(c *gin.Context) {
	admins, err := s.cfg.Admins.List(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]adminDTO, 0, len(admins))
	for index := range admins {
		out = append(out, toAdminDTO(&admins[index]))
	}
	c.JSON(http.StatusOK, gin.H{"admins": out})
}

// adminCreateRequest is the only accepted administrator creation body.
type adminCreateRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func (s *server) createAdmin(c *gin.Context) {
	var req adminCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	role := auth.Role(strings.ToUpper(strings.TrimSpace(req.Role)))
	created, err := s.cfg.Admins.CreateWithRole(c.Request.Context(), req.Username, req.Password, role)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "admin.create", "admin", "", map[string]any{
			"username": strings.TrimSpace(req.Username), "role": string(role), "error_code": "ADMIN_CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "admin.create", "admin", created.ID, map[string]any{
		"admin_id": created.ID, "username": created.Username, "role": string(created.Role),
	})
	c.JSON(http.StatusCreated, toAdminDTO(created))
}

// adminRoleRequest is the only accepted role-update body.
type adminRoleRequest struct {
	Role string `json:"role"`
}

func (s *server) updateAdminRole(c *gin.Context) {
	var req adminRoleRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	targetID := c.Param("id")
	actor, _ := auth.AdminFrom(c)
	actorID := ""
	if actor != nil {
		actorID = actor.ID
	}
	oldRole := ""
	if target, err := s.cfg.Admins.Find(c.Request.Context(), targetID); err == nil {
		oldRole = string(target.Role)
	}
	updated, err := s.cfg.Admins.UpdateRole(c.Request.Context(), actorID, targetID,
		auth.Role(strings.ToUpper(strings.TrimSpace(req.Role))))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "admin.update_role", "admin", targetID, map[string]any{
			"admin_id": targetID, "old_role": oldRole, "role": strings.ToUpper(strings.TrimSpace(req.Role)),
			"error_code": "ADMIN_ROLE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "admin.update_role", "admin", updated.ID, map[string]any{
		"admin_id": updated.ID, "username": updated.Username,
		"old_role": oldRole, "role": string(updated.Role),
	})
	c.JSON(http.StatusOK, toAdminDTO(updated))
}

func (s *server) deleteAdmin(c *gin.Context) {
	targetID := c.Param("id")
	actor, _ := auth.AdminFrom(c)
	actorID := ""
	if actor != nil {
		actorID = actor.ID
	}
	target, _ := s.cfg.Admins.Find(c.Request.Context(), targetID)
	username := ""
	if target != nil {
		username = target.Username
	}
	if err := s.cfg.Admins.Delete(c.Request.Context(), actorID, targetID); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "admin.delete", "admin", targetID, map[string]any{
			"admin_id": targetID, "username": username, "error_code": "ADMIN_DELETE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "admin.delete", "admin", targetID, map[string]any{
		"admin_id": targetID, "username": username,
	})
	c.Status(http.StatusNoContent)
}
