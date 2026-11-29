package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
)

type announcementInput struct {
	Title   string `json:"title"`
	Body    string `json:"body"`
	Enabled bool   `json:"enabled"`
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
	rows, err := s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,title,body,enabled,created_at_ms,updated_at_ms FROM announcements WHERE deleted_at_ms IS NULL ORDER BY created_at_ms DESC`)
	if err != nil {
		mapError(c, err)
		return
	}
	defer rows.Close()
	out := []gin.H{}
	for rows.Next() {
		var id, title, body string
		var enabled int
		var created, updated int64
		if err := rows.Scan(&id, &title, &body, &enabled, &created, &updated); err != nil {
			mapError(c, err)
			return
		}
		out = append(out, gin.H{"id": id, "title": title, "body": body, "enabled": enabled != 0, "created_at_ms": created, "updated_at_ms": updated})
	}
	c.JSON(http.StatusOK, gin.H{"announcements": out})
}
func (s *server) createAnnouncement(c *gin.Context) {
	var req announcementInput
	if decodeJSON(c, &req) != nil || strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	id := ulid.Make().String()
	_, err := s.cfg.DB.ExecContext(c.Request.Context(), `INSERT INTO announcements(id,title,body,enabled,created_by_user_id,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,CAST(unixepoch('subsec')*1000 AS INTEGER),CAST(unixepoch('subsec')*1000 AS INTEGER))`, id, strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), req.Enabled, adminID(c))
	if err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "announcement.create", "announcement", id, nil)
	c.JSON(http.StatusCreated, gin.H{"id": id})
}
func (s *server) updateAnnouncement(c *gin.Context) {
	var req announcementInput
	if decodeJSON(c, &req) != nil || strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	result, err := s.cfg.DB.ExecContext(c.Request.Context(), `UPDATE announcements SET title=?,body=?,enabled=?,updated_at_ms=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=? AND deleted_at_ms IS NULL`, strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), req.Enabled, c.Param("id"))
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
	rows, err := s.cfg.DB.QueryContext(c.Request.Context(), `SELECT id,name,platform,url,subscription_format,enabled,sort_order,created_at_ms,updated_at_ms FROM client_downloads ORDER BY sort_order,name`)
	if err != nil {
		mapError(c, err)
		return
	}
	defer rows.Close()
	out := []gin.H{}
	for rows.Next() {
		var id, name, platform, url, format string
		var enabled, order int
		var created, updated int64
		if err := rows.Scan(&id, &name, &platform, &url, &format, &enabled, &order, &created, &updated); err != nil {
			mapError(c, err)
			return
		}
		out = append(out, gin.H{"id": id, "name": name, "platform": platform, "url": url, "subscription_format": format, "enabled": enabled != 0, "sort_order": order, "created_at_ms": created, "updated_at_ms": updated})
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
