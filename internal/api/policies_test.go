package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"netdock/internal/auth"
)

type policyStatusResponse struct {
	UserID            string `json:"user_id"`
	ExpiryAction      string `json:"expiry_action"`
	QuotaAction       string `json:"quota_action"`
	ExpiryState       string `json:"expiry_state"`
	QuotaState        string `json:"quota_state"`
	ExpiresAtMs       *int64 `json:"expires_at_ms"`
	TrafficLimitBytes *int64 `json:"traffic_limit_bytes"`
	UsedBytes         int64  `json:"used_bytes"`
	GapCount          int    `json:"gap_count"`
	Integrity         string `json:"integrity"`
}

func TestPolicyAPIUpdatesEvaluatesAndRespectsRBAC(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	users, err := e.userRepo.ListUsers(context.Background(), "node-1")
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v", err)
	}
	userID := users[0].ID
	future := time.Now().Add(2 * time.Hour).UnixMilli()
	body, _ := json.Marshal(map[string]any{
		"expiry_action": "SUSPEND", "quota_action": "SUSPEND",
		"expires_at_ms": future, "traffic_limit_bytes": 1000,
	})
	response := e.do(t, http.MethodPatch, "/api/v1/users/"+userID+"/policy", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("policy update status = %d, body = %s", response.Code, response.Body.String())
	}
	var status policyStatusResponse
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatalf("parse policy: %v", err)
	}
	if status.ExpiryAction != "SUSPEND" || status.QuotaAction != "SUSPEND" ||
		status.ExpiryState != "OK" || status.QuotaState != "OK" {
		t.Fatalf("status = %+v", status)
	}

	list := e.do(t, http.MethodGet, "/api/v1/policies?user_id="+userID, nil, login.cookie, "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), userID) {
		t.Fatalf("policies status = %d, body = %s", list.Code, list.Body.String())
	}
	actions := e.do(t, http.MethodGet, "/api/v1/policies/"+userID+"/actions?limit=10", nil, login.cookie, "")
	if actions.Code != http.StatusOK {
		t.Fatalf("actions status = %d", actions.Code)
	}

	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='user.policy.update' AND outcome='SUCCESS'`).Scan(&details); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if !strings.Contains(details, "traffic_limit_bytes") || !strings.Contains(details, "old_expiry_action") {
		t.Fatalf("audit details = %s", details)
	}

	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-policy",
		"viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	viewer := e.loginAs(t, "viewer-policy", "viewer correct horse battery")
	if response := e.do(t, http.MethodPatch, "/api/v1/users/"+userID+"/policy",
		body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer policy update status = %d", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/policies?user_id="+userID, nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user policy read status = %d, want 403", response.Code)
	}

	for _, invalid := range []string{
		`{"expiry_action":"DROP"}`,
		`{"quota_action":"DROP"}`,
		`{"expires_at_ms":1}`,
		`{"traffic_limit_bytes":-1}`,
		`{}`,
	} {
		response := e.do(t, http.MethodPatch, "/api/v1/users/"+userID+"/policy",
			[]byte(invalid), login.cookie, login.csrf)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status = %d, want 400", invalid, response.Code)
		}
	}
}

func TestPolicyAPIShowsIndeterminateQuotaWithGap(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	users, err := e.userRepo.ListUsers(context.Background(), "node-1")
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v", err)
	}
	userID := users[0].ID
	if _, err := e.db.Exec(`INSERT INTO usage_cycles
		(id,user_id,starts_at_ms,baseline_bytes,reason,created_at_ms)
		VALUES ('policy-cycle', ?, 1000, 0, 'CREATED', 1000)`, userID); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO core_epochs
		(id,node_id,pid,process_started_ms,reason,integrity_status,opened_at_ms)
		VALUES ('policy-epoch','node-1',7,7,'DISCOVERED','OPEN',1)`); err != nil {
		t.Fatalf("epoch: %v", err)
	}
	var credentialID string
	if err := e.db.QueryRow(`SELECT id FROM user_credentials WHERE user_id=?`, userID).Scan(&credentialID); err != nil {
		t.Fatalf("credential: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO usage_ledger
		(id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,
		 counter_before,counter_after,observed_at_ms,idempotency_key,source)
		VALUES ('policy-ledger','node-1',?,?,'policy-epoch','UPLINK',500,0,500,2000,'policy-ledger-key','XRAY_STATS')`,
		userID, credentialID); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,details_json,created_at_ms)
		VALUES ('policy-gap','node-1','policy-epoch','UNGRACEFUL_EXIT',2000,'{}',2000)`); err != nil {
		t.Fatalf("gap: %v", err)
	}
	body, _ := json.Marshal(map[string]any{"quota_action": "SUSPEND", "traffic_limit_bytes": 100})
	response := e.do(t, http.MethodPatch, "/api/v1/users/"+userID+"/policy", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("policy update status = %d, body = %s", response.Code, response.Body.String())
	}
	var status policyStatusResponse
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.QuotaState != "INDETERMINATE" || status.Integrity != "INCOMPLETE" ||
		status.GapCount == 0 || status.UsedBytes != 500 {
		t.Fatalf("status = %+v", status)
	}

	clear, _ := json.Marshal(map[string]any{"clear_expiry": true, "clear_limit": true})
	response = e.do(t, http.MethodPatch, "/api/v1/users/"+userID+"/policy", clear, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body = %s", response.Code, response.Body.String())
	}
	status = policyStatusResponse{}
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.ExpiresAtMs != nil || status.TrafficLimitBytes != nil {
		t.Fatalf("cleared status = %+v", status)
	}
}
