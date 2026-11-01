package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"netdock/internal/auth"
	"netdock/internal/monitoring"
)

func TestMonitorEventsAckSummaryAndRBAC(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	signal := monitoring.Signal{
		Fingerprint: "core:node-1:process", Kind: "CORE", Severity: monitoring.SeverityCritical,
		Title: "Core process is not running", NodeID: "node-1", ResourceType: "node", ResourceID: "node-1",
		Details: map[string]any{"reason": "process_not_running"},
	}
	if err := e.monitor.Reconcile(context.Background(), "CORE", "node-1", []monitoring.Signal{signal}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	list := e.do(t, http.MethodGet, "/api/v1/monitor/events?state=OPEN&limit=10", nil, login.cookie, "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "core:node-1:process") {
		t.Fatalf("list status = %d, body = %s", list.Code, list.Body.String())
	}
	var parsed struct {
		Events []struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
			State    string `json:"state"`
		} `json:"events"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &parsed); err != nil || len(parsed.Events) != 1 || parsed.Total != 1 {
		t.Fatalf("parsed = %+v, %v", parsed, err)
	}
	eventID := parsed.Events[0].ID

	summary := e.do(t, http.MethodGet, "/api/v1/monitor/summary", nil, login.cookie, "")
	if summary.Code != http.StatusOK || !strings.Contains(summary.Body.String(), `"critical":1`) {
		t.Fatalf("summary status = %d, body = %s", summary.Code, summary.Body.String())
	}

	acked := e.do(t, http.MethodPost, "/api/v1/monitor/events/"+eventID+"/ack", nil, login.cookie, login.csrf)
	if acked.Code != http.StatusOK || !strings.Contains(acked.Body.String(), "ACKNOWLEDGED") {
		t.Fatalf("ack status = %d, body = %s", acked.Code, acked.Body.String())
	}
	if response := e.do(t, http.MethodPost, "/api/v1/monitor/events/"+eventID+"/ack", nil, login.cookie, login.csrf); response.Code != http.StatusOK {
		t.Fatalf("repeated ack status = %d", response.Code)
	}
	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='monitor.event.ack' AND outcome='SUCCESS' LIMIT 1`).Scan(&auditDetails); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if !strings.Contains(auditDetails, eventID) || !strings.Contains(auditDetails, "CRITICAL") {
		t.Fatalf("audit details = %s", auditDetails)
	}

	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-monitor",
		"viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	viewer := e.loginAs(t, "viewer-monitor", "viewer correct horse battery")
	if response := e.do(t, http.MethodPost, "/api/v1/monitor/events/"+eventID+"/ack", nil, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer ack status = %d", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/monitor/events?state=nope", nil, login.cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid filter status = %d", response.Code)
	}
}

func TestWebhookAPIIsOwnerOnlyAndNeverEchoesSecret(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)
	body := []byte(`{"url":"https://hooks.example.com/netdock","secret":"super-secret-signing-key"}`)
	response := e.do(t, http.MethodPut, "/api/v1/monitor/webhook", body, owner.cookie, owner.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("put webhook status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "super-secret") || strings.Contains(response.Body.String(), "secret_ciphertext") {
		t.Fatalf("webhook response leaks the secret: %s", response.Body.String())
	}
	get := e.do(t, http.MethodGet, "/api/v1/monitor/webhook", nil, owner.cookie, "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"secret_set":true`) {
		t.Fatalf("get webhook = %d %s", get.Code, get.Body.String())
	}
	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='monitor.webhook.update' AND outcome='SUCCESS'`).Scan(&auditDetails); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if strings.Contains(auditDetails, "super-secret") || strings.Contains(auditDetails, "hooks.example.com") {
		t.Fatalf("webhook audit leaks configuration: %s", auditDetails)
	}

	if _, err := e.adminRepo.CreateWithRole(context.Background(), "admin-monitor",
		"admin correct horse battery", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	admin := e.loginAs(t, "admin-monitor", "admin correct horse battery")
	if response := e.do(t, http.MethodGet, "/api/v1/monitor/webhook", nil, admin.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("admin webhook read status = %d, want 403", response.Code)
	}
	for _, target := range []string{
		`{"url":"http://hooks.example.com/x","secret":"super-secret-signing-key"}`,
		`{"url":"https://127.0.0.1/x","secret":"super-secret-signing-key"}`,
		`{"url":"https://hooks.example.com/x?token=leak","secret":"super-secret-signing-key"}`,
	} {
		response := e.do(t, http.MethodPut, "/api/v1/monitor/webhook", []byte(target), owner.cookie, owner.csrf)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("ssrf target %s status = %d", target, response.Code)
		}
	}
	if response := e.do(t, http.MethodDelete, "/api/v1/monitor/webhook", nil, owner.cookie, owner.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("delete webhook status = %d", response.Code)
	}
	get = e.do(t, http.MethodGet, "/api/v1/monitor/webhook", nil, owner.cookie, "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"configured":false`) {
		t.Fatalf("deleted webhook = %d %s", get.Code, get.Body.String())
	}
}
