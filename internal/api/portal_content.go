package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
)

type announcementInput struct {
	PublishAt *int64 `json:"publish_at_ms"`
	Rich      bool   `json:"rich"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Enabled   bool   `json:"enabled"`
}
type clientInput struct {
	Name               string `json:"name"`
	Platform           string `json:"platform"`
	URL                string `json:"url"`
	SubscriptionFormat string `json:"subscription_format"`
	Enabled            bool   `json:"enabled"`
	SortOrder          int    `json:"sort_order"`
}

func (s *server) listAnnouncements(c *gin.Context) {
	rows, err := s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,title,body,enabled,publish_at_ms,rich,created_at_ms,updated_at_ms FROM announcements WHERE deleted_at_ms IS NULL ORDER BY created_at_ms DESC`)
	if err != nil {
		mapError(c, err)
		return
	}
	defer rows.Close()
	out := []gin.H{}
	for rows.Next() {
		var id, title, body string
		var at *int64
		var rich bool
		var enabled int
		var created, updated int64
		if err := rows.Scan(&id, &title, &body, &enabled, &at, &rich, &created, &updated); err != nil {
			mapError(c, err)
			return
		}
		out = append(out, gin.H{"id": id, "title": title, "body": body, "publish_at_ms": at, "rich": rich, "enabled": enabled != 0, "created_at_ms": created, "updated_at_ms": updated})
	}
	c.JSON(http.StatusOK, gin.H{"announcements": out})
}
func (s *server) createAnnouncement(c *gin.Context) {
	var req announcementInput
	if decodeJSON(c, &req) != nil || strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" || len(req.Body) > 65536 || (req.PublishAt != nil && (*req.PublishAt <= 0 || *req.PublishAt > 253402300799999)) {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	id := ulid.Make().String()
	_, err := s.cfg.DB.ExecContext(c.Request.Context(), `INSERT INTO announcements(id,title,body,enabled,publish_at_ms,rich,created_by_user_id,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,?,CAST(unixepoch('subsec')*1000 AS INTEGER),CAST(unixepoch('subsec')*1000 AS INTEGER))`, id, strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), req.Enabled, req.PublishAt, req.Rich, adminID(c))
	if err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "announcement.create", "announcement", id, nil)
	c.JSON(http.StatusCreated, gin.H{"id": id})
}
func (s *server) updateAnnouncement(c *gin.Context) {
	var req announcementInput
	if decodeJSON(c, &req) != nil || strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" || len(req.Body) > 65536 || (req.PublishAt != nil && (*req.PublishAt <= 0 || *req.PublishAt > 253402300799999)) {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	result, err := s.cfg.DB.ExecContext(c.Request.Context(), `UPDATE announcements SET title=?,body=?,enabled=?,publish_at_ms=COALESCE(?,CASE WHEN ? AND (enabled=0 OR publish_at_ms>CAST(unixepoch('subsec')*1000 AS INTEGER)) THEN CAST(unixepoch('subsec')*1000 AS INTEGER) END),rich=?,updated_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=? AND deleted_at_ms IS NULL`, strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), req.Enabled, req.PublishAt, req.Enabled, req.Rich, c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the announcement does not exist")
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "announcement.update", "announcement", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}
func (s *server) deleteAnnouncement(c *gin.Context) {
	_, err := s.cfg.DB.ExecContext(c.Request.Context(), `UPDATE announcements SET deleted_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER),enabled=0,updated_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=?`, c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "announcement.delete", "announcement", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}

func validClient(req clientInput) bool {
	return strings.TrimSpace(req.Name) != "" && strings.TrimSpace(req.Platform) != "" && strings.HasPrefix(strings.TrimSpace(req.URL), "https://") && (req.SubscriptionFormat == "clash" || req.SubscriptionFormat == "surge" || req.SubscriptionFormat == "v2ray" || req.SubscriptionFormat == "singbox" || req.SubscriptionFormat == "links")
}
func (s *server) listClientDownloads(c *gin.Context) {
	rows, err := s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,name,platform,url,subscription_format,enabled,sort_order,created_at_ms,updated_at_ms,guide,guide_enabled FROM client_downloads ORDER BY sort_order,name`)
	if err != nil {
		mapError(c, err)
		return
	}
	defer rows.Close()
	out := []gin.H{}
	for rows.Next() {
		var id, name, platform, url, format string
		var guide string
		var listed bool
		var enabled, order int
		var created, updated int64
		if err := rows.Scan(&id, &name, &platform, &url, &format, &enabled, &order, &created, &updated, &guide, &listed); err != nil {
			mapError(c, err)
			return
		}
		out = append(out, gin.H{"id": id, "name": name, "platform": platform, "url": url, "subscription_format": format, "enabled": enabled != 0, "sort_order": order, "guide": guide, "guide_enabled": listed, "created_at_ms": created, "updated_at_ms": updated})
	}
	c.JSON(http.StatusOK, gin.H{"clients": out})
}
func (s *server) createClientDownload(c *gin.Context) {
	var req clientInput
	if decodeJSON(c, &req) != nil || !validClient(req) {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	id := ulid.Make().String()
	_, err := s.cfg.DB.ExecContext(c.Request.Context(), `INSERT INTO client_downloads(id,name,platform,url,subscription_format,enabled,sort_order,created_by_user_id,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,?,?,CAST(unixepoch('subsec')*1000 AS INTEGER),CAST(unixepoch('subsec')*1000 AS INTEGER))`, id, strings.TrimSpace(req.Name), strings.TrimSpace(req.Platform), strings.TrimSpace(req.URL), req.SubscriptionFormat, req.Enabled, req.SortOrder, adminID(c))
	if err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "client.create", "client", id, nil)
	c.JSON(http.StatusCreated, gin.H{"id": id})
}
func (s *server) updateClientDownload(c *gin.Context) {
	var req clientInput
	if decodeJSON(c, &req) != nil || !validClient(req) {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	result, err := s.cfg.DB.ExecContext(c.Request.Context(), `UPDATE client_downloads SET name=?,platform=?,url=?,subscription_format=?,enabled=?,sort_order=?,updated_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=?`, strings.TrimSpace(req.Name), strings.TrimSpace(req.Platform), strings.TrimSpace(req.URL), req.SubscriptionFormat, req.Enabled, req.SortOrder, c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the client does not exist")
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "client.update", "client", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}
func (s *server) deleteClientDownload(c *gin.Context) {
	result, err := s.cfg.DB.ExecContext(c.Request.Context(), `DELETE FROM client_downloads WHERE id=?`, c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the client does not exist")
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "client.delete", "client", c.Param("id"), nil)
	c.Status(http.StatusNoContent)
}

func (s *server) updateClientGuide(c *gin.Context) {
	var req struct {
		Guide   string `json:"guide"`
		Enabled bool   `json:"enabled"`
	}
	if decodeJSON(c, &req) != nil || len(req.Guide) > 65536 || (req.Enabled && strings.TrimSpace(req.Guide) == "") {
		writeError(c, 400, "INVALID_REQUEST", "invalid guide")
		return
	}
	id := c.Param("id")
	result, err := s.cfg.DB.ExecContext(c.Request.Context(), `UPDATE client_downloads SET guide=?,guide_enabled=?,updated_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=?`, strings.TrimSpace(req.Guide), req.Enabled, id)
	if err != nil {
		mapError(c, err)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(c, 404, "NOT_FOUND", "the client does not exist")
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "client.guide.update", "client", id, nil)
	c.Status(http.StatusNoContent)
}
