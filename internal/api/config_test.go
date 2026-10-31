package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/deployment"
)

type apiDraftValidator struct {
	valid bool
	calls int
}

func (v *apiDraftValidator) Validate(context.Context, string, []string) (core.ValidationReport, error) {
	v.calls++
	return core.ValidationReport{Valid: v.valid, Validator: "fake-xray", BinarySHA256: "binary-sha"}, nil
}

type apiTLSPair struct{}

func (apiTLSPair) ValidatePair(string, string) error { return nil }

type fakeRollbacker struct {
	req deployment.RollbackRequest
	dep *deployment.Deployment
	err error
}

func (f *fakeRollbacker) Rollback(_ context.Context, req deployment.RollbackRequest) (*deployment.Deployment, error) {
	f.req = req
	return f.dep, f.err
}

const apiDraftContent = `{
  "api": {"tag": "api", "services": ["HandlerService", "StatsService"]},
  "stats": {},
  "inbounds": [
    {"tag": "api", "listen": "127.0.0.1", "port": 10085, "protocol": "dokodemo-door", "settings": {}},
    {"tag": "trojan-tls", "listen": "0.0.0.0", "port": 8443, "protocol": "trojan",
     "settings": {"clients": [{"email": "nd:a", "password": "draft-api-secret"}]},
     "streamSettings": {"security": "tls", "tlsSettings": {"certificates": [
        {"certificateFile": "/tls/example.com.crt", "keyFile": "/tls/example.com.key"}]}}}
  ]
}`

func TestDraftSaveAndReadAreAuthenticatedAndBounded(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	body := []byte(`{"node_id":"node-1","content":` + apiDraftContent + `}`)
	if response := e.do(t, http.MethodPut, "/api/v1/config/draft", body, login.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("save without CSRF status = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodPut, "/api/v1/config/draft", body, nil, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated save status = %d, want 401", response.Code)
	}
	response := e.do(t, http.MethodPut, "/api/v1/config/draft", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("save status = %d, body = %s", response.Code, response.Body.String())
	}
	var saved struct {
		NodeID        string `json:"node_id"`
		ContentSHA256 string `json:"content_sha256"`
		UpdatedAtMs   int64  `json:"updated_at_ms"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &saved); err != nil {
		t.Fatalf("parse save: %v", err)
	}
	if saved.NodeID != "node-1" || saved.ContentSHA256 == "" || saved.UpdatedAtMs == 0 {
		t.Fatalf("saved = %+v", saved)
	}
	if strings.Contains(response.Body.String(), "draft-api-secret") {
		t.Fatal("the save response echoes the draft content")
	}
	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='config.draft.save' AND outcome='SUCCESS'`).Scan(&details); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(details, "draft-api-secret") || strings.Contains(details, "nd:a") ||
		strings.Contains(details, "certificateFile") {
		t.Fatalf("the draft audit leaks content: %s", details)
	}

	response = e.do(t, http.MethodGet, "/api/v1/config/draft?node_id=node-1", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("get draft status = %d", response.Code)
	}
	var loaded struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("parse draft: %v", err)
	}
	if !strings.Contains(string(loaded.Content), `"trojan-tls"`) {
		t.Fatalf("draft content = %s", loaded.Content)
	}

	oversized := strings.Repeat("x", config.MaxDraftBytes)
	bigBody := []byte(`{"node_id":"node-1","content":{"payload":"` + oversized + `"}}`)
	if response := e.do(t, http.MethodPut, "/api/v1/config/draft", bigBody, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("oversized save status = %d, want 400", response.Code)
	}
}

func TestDraftValidateReturnsSemanticAndPinnedResults(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if response := e.do(t, http.MethodPut, "/api/v1/config/draft",
		[]byte(`{"node_id":"node-1","content":`+apiDraftContent+`}`), login.cookie, login.csrf); response.Code != http.StatusOK {
		t.Fatalf("save status = %d", response.Code)
	}
	response := e.do(t, http.MethodPost, "/api/v1/config/validate",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("validate status = %d, body = %s", response.Code, response.Body.String())
	}
	var report struct {
		Valid      bool     `json:"valid"`
		Errors     []string `json:"errors"`
		Validator  string   `json:"validator"`
		ContentSHA string   `json:"content_sha256"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatalf("parse validate: %v", err)
	}
	if !report.Valid || report.Validator != "fake-xray" || report.ContentSHA == "" {
		t.Fatalf("report = %+v", report)
	}
	if _, err := e.db.Exec(`UPDATE config_drafts SET content = '{"stats":{},"inbounds":[]}' WHERE node_id='node-1'`); err != nil {
		t.Fatal(err)
	}
	response = e.do(t, http.MethodPost, "/api/v1/config/validate",
		[]byte(`{"node_id":"node-1"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("semantic validate status = %d", response.Code)
	}
	report = struct {
		Valid      bool     `json:"valid"`
		Errors     []string `json:"errors"`
		Validator  string   `json:"validator"`
		ContentSHA string   `json:"content_sha256"`
	}{}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatalf("parse semantic validate: %v", err)
	}
	if report.Valid || !strings.Contains(strings.Join(report.Errors, "; "), "api") {
		t.Fatalf("semantic report = %+v", report)
	}
}

func TestRevisionDetailNeverExposesContentPaths(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	lease, err := coordination.NewCoordinator(e.db).Acquire(context.Background(), "node-1",
		coordination.OwnerCheckpoint, "revision-detail-test", time.Minute)
	if err != nil {
		t.Fatalf("acquire lease: %v", err)
	}
	defer func() { _ = lease.Release(context.Background()) }()
	var generation int64
	if err := e.db.QueryRow(`SELECT desired_generation FROM nodes WHERE id='node-1'`).Scan(&generation); err != nil {
		t.Fatalf("read generation: %v", err)
	}
	prepared, err := e.store.Prepare(context.Background(), config.PrepareRequest{
		NodeID: "node-1", Generation: generation, Kind: config.KindRelease, Content: []byte(apiDraftContent),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := e.store.Activate(context.Background(), lease, prepared)
	if err != nil {
		t.Fatalf("InsertPreparedRevision: %v", err)
	}
	response := e.do(t, http.MethodGet, "/api/v1/config/revisions/"+revision.ID, nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("detail status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), revision.ContentPath) ||
		strings.Contains(response.Body.String(), "content_path") ||
		strings.Contains(response.Body.String(), "draft-api-secret") {
		t.Fatalf("the revision detail leaks content: %s", response.Body.String())
	}
	var detail struct {
		ID            string `json:"id"`
		ContentSHA256 string `json:"content_sha256"`
		Summary       *struct {
			Inbounds []struct {
				Tag   string `json:"tag"`
				Port  uint32 `json:"port"`
				Users int    `json:"users"`
			} `json:"inbounds"`
			TotalUsers int `json:"total_users"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatalf("parse detail: %v", err)
	}
	if detail.ID != revision.ID || detail.ContentSHA256 != revision.ContentSHA256 {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Summary == nil || detail.Summary.TotalUsers != 1 || len(detail.Summary.Inbounds) != 2 {
		t.Fatalf("summary = %+v", detail.Summary)
	}
}

func TestRollbackDelegatesToTheDeploymentServiceAndAudits(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	body := []byte(`{"node_id":"node-1","revision_id":"rev-1","expected_active_hash":"hash-1"}`)
	if response := e.do(t, http.MethodPost, "/api/v1/config/rollback", body, login.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("rollback without CSRF status = %d", response.Code)
	}
	response := e.do(t, http.MethodPost, "/api/v1/config/rollback", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("rollback status = %d, body = %s", response.Code, response.Body.String())
	}
	if e.rollbacker.req.NodeID != "node-1" || e.rollbacker.req.RevisionID != "rev-1" ||
		e.rollbacker.req.ExpectedActiveHash != "hash-1" {
		t.Fatalf("rollback request = %+v", e.rollbacker.req)
	}
	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='config.rollback' AND outcome='SUCCESS'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("rollback audit records = %d, want 1", audits)
	}
	smuggled := []byte(`{"node_id":"node-1","revision_id":"rev-1","command":"systemctl restart xray"}`)
	if response := e.do(t, http.MethodPost, "/api/v1/config/rollback", smuggled, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("smuggled rollback status = %d, want 400", response.Code)
	}
}
