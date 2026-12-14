package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"netdock/internal/auth"
	"netdock/internal/subscription"
)

type portalAnnouncement struct {
	ID, Title, Body string
	CreatedAtMs     int64
}

func (s *server) portalOverview(c *gin.Context) {
	account, ok := auth.AdminFrom(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	var status string
	var expires, limit, next sql.NullInt64
	var now int64
	var up, down int64
	if err := s.cfg.DB.QueryRowContext(c.Request.Context(), `
		SELECT u.status,u.expires_at_ms,u.traffic_limit_bytes,
		       COALESCE(t.uplink_bytes,0),COALESCE(t.downlink_bytes,0),
               CAST(unixepoch('subsec')*1000 AS INTEGER),
               (SELECT MIN(publish_at_ms) FROM announcements WHERE enabled=1 AND deleted_at_ms IS NULL AND publish_at_ms>CAST(unixepoch('subsec')*1000 AS INTEGER))
		FROM users u LEFT JOIN usage_user_totals t ON t.user_id=u.id
		WHERE u.id=? AND u.archived_at_ms IS NULL`, account.ID).Scan(
		&status, &expires, &limit, &up, &down, &now, &next); err != nil {
		mapError(c, err)
		return
	}
	rows, err := s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,title,body,rich,COALESCE(publish_at_ms,created_at_ms) AS published FROM announcements WHERE enabled=1 AND deleted_at_ms IS NULL AND (publish_at_ms IS NULL OR publish_at_ms<=?) ORDER BY published DESC LIMIT 50`, now)
	if err != nil {
		mapError(c, err)
		return
	}
	announcements := []gin.H{}
	for rows.Next() {
		var rich bool
		var id, title, body string
		var created int64
		if err := rows.Scan(&id, &title, &body, &rich, &created); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		announcements = append(announcements, gin.H{"id": id, "title": title, "body": body, "rich": rich, "created_at_ms": created})
	}
	rows.Close()
	rows, err = s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,name,platform,url,subscription_format,CASE WHEN guide_enabled=1 THEN guide ELSE '' END FROM client_downloads WHERE enabled=1 ORDER BY sort_order,name`)
	if err != nil {
		mapError(c, err)
		return
	}
	downloads := []gin.H{}
	for rows.Next() {
		var id, name, platform, url, format, guide string
		if err := rows.Scan(&id, &name, &platform, &url, &format, &guide); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		downloads = append(downloads, gin.H{"id": id, "name": name, "platform": platform, "url": url, "guide": guide, "subscription_format": format})
	}
	rows.Close()
	response := gin.H{"user": gin.H{"id": account.ID, "username": account.Username, "display_name": account.DisplayName, "role": account.Role, "status": status, "must_change_password": account.MustChangePassword}, "traffic": gin.H{"uplink_bytes": up, "downlink_bytes": down, "used_bytes": up + down}, "announcements": announcements, "clients": downloads}
	if next.Valid {
		response["announcement_refresh_ms"] = next.Int64 - now
	}
	if expires.Valid {
		response["expires_at_ms"] = expires.Int64
	}
	if limit.Valid {
		response["traffic_limit_bytes"] = limit.Int64
	}
	c.JSON(http.StatusOK, response)
}

func (s *server) portalSubscriptions(c *gin.Context) {
	account, ok := auth.AdminFrom(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	current, err := s.cfg.Subscriptions.Current(c.Request.Context(), account.ID, account.ID)
	if errors.Is(err, subscription.ErrTokenNotFound) {
		c.JSON(http.StatusOK, gin.H{"current": nil})
		return
	}
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"current": gin.H{
		"id": current.Token.ID, "label": current.Token.Label,
		"created_at_ms": current.Token.CreatedAtMs, "urls": current.URLs,
	}})
}

func (s *server) createPortalSubscription(c *gin.Context) {
	account, ok := auth.AdminFrom(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	created, err := s.cfg.Subscriptions.Create(c.Request.Context(), account.ID, req.Label, nil, account.ID)
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusCreated, subscriptionCreatedDTO{Token: created.Plaintext, URL: created.URL, URLComplete: created.URLComplete, Subscription: toSubscriptionTokenDTO(created.Token)})
}

func (s *server) portalOwnsSubscription(c *gin.Context, userID, tokenID string) bool {
	tokens, err := s.cfg.Subscriptions.List(c.Request.Context(), userID)
	if err != nil {
		mapError(c, err)
		return false
	}
	for _, token := range tokens {
		if token.ID == tokenID {
			return true
		}
	}
	writeError(c, http.StatusNotFound, "NOT_FOUND", "the subscription was not found")
	return false
}

func (s *server) rotatePortalSubscription(c *gin.Context) {
	account, ok := auth.AdminFrom(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	id := c.Param("id")
	if !s.portalOwnsSubscription(c, account.ID, id) {
		return
	}
	created, err := s.cfg.Subscriptions.Rotate(c.Request.Context(), id, account.ID)
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusCreated, subscriptionCreatedDTO{Token: created.Plaintext, URL: created.URL, URLComplete: created.URLComplete, Subscription: toSubscriptionTokenDTO(created.Token)})
}

func (s *server) revokePortalSubscription(c *gin.Context) {
	account, ok := auth.AdminFrom(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	id := c.Param("id")
	if !s.portalOwnsSubscription(c, account.ID, id) {
		return
	}
	if err := s.cfg.Subscriptions.Revoke(c.Request.Context(), id); err != nil {
		mapError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
