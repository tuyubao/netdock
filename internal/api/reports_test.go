package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"netdock/internal/audit"
	"netdock/internal/secret"
)

func TestCSVSafeEscapesFormulaInjection(t *testing.T) {
	cases := map[string]string{
		"Alice":       "Alice",
		"=SUM(1,1)":   "'=SUM(1,1)",
		"+cmd":        "'+cmd",
		"-2+3":        "'-2+3",
		"@import":     "'@import",
		"\t=cmd":      "'\t=cmd",
		"  =cmd":      "'  =cmd",
		"plain,comma": "plain,comma",
		"'already":    "'already",
	}
	for input, want := range cases {
		if got := csvSafe(input); got != want {
			t.Fatalf("csvSafe(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAuditLogEndpointFiltersAndPaginates(t *testing.T) {
	e := newAPIEnv(t)
	repo := audit.NewRepository(e.db, secret.NewRedactor())
	for index, action := range []string{"user.create", "user.create", "inbound.update"} {
		event := audit.NewEvent(action, "user", audit.OutcomeSuccess)
		event.CreatedAtMs = int64(1000 + index*1000)
		event.Details = map[string]any{"node_id": "node-1", "generation": index + 1}
		if err := repo.Append(context.Background(), event); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	login := e.login(t)
	actorResponse := e.do(t, http.MethodGet, "/api/v1/audit-logs?action=admin.login&limit=10", nil, login.cookie, "")
	var actors struct {
		Logs []struct {
			ActorName string `json:"actor_name"`
		} `json:"logs"`
	}
	if actorResponse.Code != http.StatusOK || json.Unmarshal(actorResponse.Body.Bytes(), &actors) != nil || len(actors.Logs) == 0 || actors.Logs[0].ActorName != e.adminName {
		t.Fatalf("audit actor response = %d %s", actorResponse.Code, actorResponse.Body.String())
	}
	response := e.do(t, http.MethodGet,
		"/api/v1/audit-logs?action=user.create&limit=1&offset=0", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("audit status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Logs []struct {
			Action  string         `json:"action"`
			Details map[string]any `json:"details"`
		} `json:"logs"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("parse audit: %v", err)
	}
	if result.Total != 2 || len(result.Logs) != 1 || result.Limit != 1 || result.Offset != 0 {
		t.Fatalf("result = %+v", result)
	}
	if result.Logs[0].Details["node_id"] != "node-1" {
		t.Fatalf("details = %+v", result.Logs[0].Details)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/audit-logs?outcome=MAYBE", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("bad outcome status = %d, want 400", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/audit-logs?limit=1000", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("oversized page status = %d, want 400", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/audit-logs?since_ms=5000&until_ms=1000", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("inverted range status = %d, want 400", response.Code)
	}
}

func seedTrafficReportRows(t *testing.T, e *apiEnv) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO core_epochs
		(id,node_id,pid,process_started_ms,reason,integrity_status,anomaly_reason,opened_at_ms,last_sampled_at_ms)
		VALUES ('epoch-report','node-1',10,0,'START','INCOMPLETE','UNGRACEFUL_EXIT','1000',4000)`); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,details_json,created_at_ms)
		VALUES ('gap-report','node-1','epoch-report','UNGRACEFUL_EXIT',2000,'{}',2000)`); err != nil {
		t.Fatalf("insert gap: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE users SET display_name='=SUM(1,1)'`); err != nil {
		t.Fatalf("rename user: %v", err)
	}
	var userID, credentialID string
	if err := e.db.QueryRow(`SELECT user_id, id FROM user_credentials LIMIT 1`).Scan(&userID, &credentialID); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	for index, direction := range []string{"UPLINK", "DOWNLINK"} {
		if _, err := e.db.Exec(`INSERT INTO usage_ledger
			(id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key,source)
			VALUES (?, 'node-1', ?, ?, 'epoch-report', ?, 100, 0, 100, 2500, ?, 'XRAY_STATS')`,
			"ledger-"+direction, userID, credentialID, direction, "idem-"+direction); err != nil {
			t.Fatalf("insert ledger %d: %v", index, err)
		}
	}
}

func TestTrafficSeriesRankingAndCSVEndpoints(t *testing.T) {
	e := newAPIEnv(t)
	seedTrafficReportRows(t, e)
	login := e.login(t)
	rangeQuery := url.Values{"node_id": {"node-1"}, "since_ms": {"1000"}, "until_ms": {"5000"}}
	response := e.do(t, http.MethodGet, "/api/v1/traffic/series?"+rangeQuery.Encode(), nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("series status = %d, body = %s", response.Code, response.Body.String())
	}
	var series struct {
		Points []struct {
			UplinkBytes   int64 `json:"uplink_bytes"`
			DownlinkBytes int64 `json:"downlink_bytes"`
		} `json:"points"`
		Integrity string `json:"integrity"`
		Gaps      []struct {
			Reason string `json:"reason"`
		} `json:"gaps"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &series); err != nil {
		t.Fatalf("parse series: %v", err)
	}
	if len(series.Points) != 1 || series.Points[0].UplinkBytes != 100 || series.Points[0].DownlinkBytes != 100 {
		t.Fatalf("series = %+v", series)
	}
	if series.Integrity != "INCOMPLETE" || len(series.Gaps) != 1 {
		t.Fatalf("integrity/gaps = %s/%d", series.Integrity, len(series.Gaps))
	}

	response = e.do(t, http.MethodGet, "/api/v1/traffic/ranking?"+rangeQuery.Encode(), nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("ranking status = %d, body = %s", response.Code, response.Body.String())
	}
	var ranking struct {
		Entries []struct {
			UserID      string `json:"user_id"`
			DisplayName string `json:"display_name"`
			TotalBytes  int64  `json:"total_bytes"`
		} `json:"entries"`
		Integrity string `json:"integrity"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &ranking); err != nil {
		t.Fatalf("parse ranking: %v", err)
	}
	if len(ranking.Entries) != 1 || ranking.Entries[0].TotalBytes != 200 ||
		ranking.Entries[0].DisplayName != "=SUM(1,1)" || ranking.Integrity != "INCOMPLETE" {
		t.Fatalf("ranking = %+v", ranking)
	}

	response = e.do(t, http.MethodGet, "/api/v1/traffic/export.csv?"+rangeQuery.Encode(), nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("csv status = %d, body = %s", response.Code, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/csv") {
		t.Fatalf("content type = %q", contentType)
	}
	records, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("csv records = %v", records)
	}
	header := strings.Join(records[0], ",")
	if !strings.Contains(header, "integrity") || !strings.Contains(header, "gap_count") {
		t.Fatalf("csv header = %v", records[0])
	}
	row := records[1]
	if row[1] != "'=SUM(1,1)" {
		t.Fatalf("display name was not escaped: %v", row)
	}
	if row[len(row)-2] != "INCOMPLETE" || row[len(row)-1] != "1" {
		t.Fatalf("csv integrity columns = %v", row)
	}

	if response := e.do(t, http.MethodGet, "/api/v1/traffic/series?node_id=node-1", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("unbounded series status = %d, want 400", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/traffic/ranking?node_id=node-1&since_ms=1000&until_ms=5000&limit=1000", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("oversized ranking status = %d, want 400", response.Code)
	}
}
