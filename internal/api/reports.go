package api

import (
	"context"
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/traffic"
)

type auditEntryDTO struct {
	audit.Entry
	ActorName string `json:"actor_name,omitempty"`
}

// listAuditLogs returns a bounded, filtered audit page.
func (s *server) listAuditLogs(c *gin.Context) {
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	offset, err := parseIntQuery(c, "offset", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "offset is invalid")
		return
	}
	since, err := parseInt64Query(c, "since_ms", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "since_ms is invalid")
		return
	}
	until, err := parseInt64Query(c, "until_ms", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "until_ms is invalid")
		return
	}
	filter := audit.QueryFilter{
		ActorID:      strings.TrimSpace(c.Query("actor_id")),
		Action:       strings.TrimSpace(c.Query("action")),
		ResourceType: strings.TrimSpace(c.Query("resource_type")),
		ResourceID:   strings.TrimSpace(c.Query("resource_id")),
		Outcome:      audit.Outcome(strings.ToUpper(strings.TrimSpace(c.Query("outcome")))),
		SinceMs:      since, UntilMs: until, Limit: limit, Offset: offset,
	}
	result, err := s.cfg.Audits.Query(c.Request.Context(), filter)
	if err != nil {
		mapError(c, err)
		return
	}
	actorNames, err := s.auditActorNames(c.Request.Context(), result.Entries)
	if err != nil {
		mapError(c, err)
		return
	}
	logs := make([]auditEntryDTO, 0, len(result.Entries))
	for _, entry := range result.Entries {
		logs = append(logs, auditEntryDTO{Entry: entry, ActorName: actorNames[entry.ActorID]})
	}
	c.JSON(http.StatusOK, gin.H{
		"logs": logs, "total": result.Total,
		"limit": result.Limit, "offset": result.Offset,
	})
}

func (s *server) auditActorNames(ctx context.Context, entries []audit.Entry) (map[string]string, error) {
	ids := make([]string, 0)
	seen := make(map[string]bool)
	for _, entry := range entries {
		if entry.ActorType == string(audit.ActorAdmin) && entry.ActorID != "" && !seen[entry.ActorID] {
			seen[entry.ActorID] = true
			ids = append(ids, entry.ActorID)
		}
	}
	names := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return names, nil
	}
	args := make([]any, len(ids))
	marks := make([]string, len(ids))
	for i, id := range ids {
		args[i], marks[i] = id, "?"
	}
	rows, err := s.cfg.DB.QueryContext(ctx, `SELECT id, username FROM users WHERE id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, username string
		if err := rows.Scan(&id, &username); err != nil {
			return nil, err
		}
		names[id] = username
	}
	return names, rows.Err()
}

// trafficReportQuery parses the shared time-range parameters.
func (s *server) trafficReportQuery(c *gin.Context) (string, int64, int64, bool) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	since, err := parseInt64Query(c, "since_ms", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "since_ms is invalid")
		return "", 0, 0, false
	}
	until, err := parseInt64Query(c, "until_ms", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "until_ms is invalid")
		return "", 0, 0, false
	}
	return nodeID, since, until, true
}

func (s *server) trafficSeries(c *gin.Context) {
	nodeID, since, until, ok := s.trafficReportQuery(c)
	if !ok {
		return
	}
	bucket, err := parseInt64Query(c, "bucket_ms", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "bucket_ms is invalid")
		return
	}
	report, err := s.cfg.Traffic.Series(c.Request.Context(), traffic.SeriesQuery{
		NodeID: nodeID, UserID: strings.TrimSpace(c.Query("user_id")),
		SinceMs: since, UntilMs: until, BucketMs: bucket,
	})
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, report)
}

func (s *server) trafficRanking(c *gin.Context) {
	nodeID, since, until, ok := s.trafficReportQuery(c)
	if !ok {
		return
	}
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	report, err := s.cfg.Traffic.Ranking(c.Request.Context(), traffic.RankingQuery{
		NodeID: nodeID, SinceMs: since, UntilMs: until, Limit: limit,
	})
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, report)
}

// trafficExportCSV exports the bounded ranking. Integrity and gap columns are
// explicit, and every text cell is formula-injection safe.
func (s *server) trafficExportCSV(c *gin.Context) {
	nodeID, since, until, ok := s.trafficReportQuery(c)
	if !ok {
		return
	}
	limit, err := parseIntQuery(c, "limit", 0)
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "limit is invalid")
		return
	}
	report, err := s.cfg.Traffic.Ranking(c.Request.Context(), traffic.RankingQuery{
		NodeID: nodeID, SinceMs: since, UntilMs: until, Limit: limit,
	})
	if err != nil {
		mapError(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="netdock-traffic.csv"`)
	writer := csv.NewWriter(c.Writer)
	header := []string{"user_id", "display_name", "uplink_bytes", "downlink_bytes",
		"total_bytes", "epochs_truncated", "gaps_truncated", "integrity", "gap_count"}
	if err := writer.Write(header); err != nil {
		return
	}
	for _, entry := range report.Entries {
		row := []string{
			csvSafe(entry.UserID), csvSafe(entry.DisplayName),
			strconv.FormatInt(entry.UplinkBytes, 10), strconv.FormatInt(entry.DownlinkBytes, 10),
			strconv.FormatInt(entry.TotalBytes, 10),
			strconv.FormatBool(report.EpochsTruncated), strconv.FormatBool(report.GapsTruncated),
			csvSafe(report.Integrity), strconv.Itoa(len(report.Gaps)),
		}
		if err := writer.Write(row); err != nil {
			return
		}
	}
	writer.Flush()
}

// csvSafe neutralizes spreadsheet formula injection. A cell starting (after
// optional whitespace) with =, +, -, @, tab or carriage return gets a leading
// apostrophe, which spreadsheets treat as a literal text prefix.
func csvSafe(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if trimmed == "" {
		return value
	}
	switch trimmed[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	}
	return value
}

func parseIntQuery(c *gin.Context, key string, fallback int) (int, error) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, err
	}
	return value, nil
}

func parseInt64Query(c *gin.Context, key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, err
	}
	return value, nil
}
