package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"netdock/internal/auth"
)

func validSubscriptionConfigBody(revision int64) map[string]any {
	return map[string]any{
		"expected_revision": revision,
		"title":             "Team Subscription", "description": "Refresh to receive current rules",
		"default_policy": "group-auto", "clash_mixed_port": 7890, "surge_log_level": "info",
		"client_cards": []map[string]any{
			{"client": "clash", "enabled": true, "position": 0},
			{"client": "surge", "enabled": true, "position": 1},
			{"client": "links", "enabled": true, "position": 2},
		},
		"groups": []map[string]any{{
			"id": "group-auto", "name": "AUTO", "type": "select", "position": 0,
			"test_url": "", "interval_seconds": 0,
			"members": []map[string]any{{"target": "ALL_PROXIES", "position": 0}, {"target": "DIRECT", "position": 1}},
		}},
		"rules": []map[string]any{{
			"id": "rule-1", "enabled": true, "type": "domain_suffix", "value": "example.com",
			"policy": "group-auto", "no_resolve": false, "position": 0,
		}},
	}
}

func TestSubscriptionConfigManagementRBACValidationPreviewAndConflict(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)

	get := e.do(t, http.MethodGet, "/api/v1/subscription-config", nil, owner.cookie, "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"revision":1`) || !strings.Contains(get.Body.String(), `"client":"clash"`) {
		t.Fatalf("get status=%d body=%s", get.Code, get.Body.String())
	}

	invalid := validSubscriptionConfigBody(1)
	invalid["default_policy"] = "missing"
	body, _ := json.Marshal(invalid)
	validation := e.do(t, http.MethodPost, "/api/v1/subscription-config/validate", body, owner.cookie, owner.csrf)
	if validation.Code != http.StatusOK || !strings.Contains(validation.Body.String(), `"valid":false`) || !strings.Contains(validation.Body.String(), `"path":"default_policy"`) {
		t.Fatalf("validate status=%d body=%s", validation.Code, validation.Body.String())
	}

	valid := validSubscriptionConfigBody(1)
	body, _ = json.Marshal(valid)
	preview := e.do(t, http.MethodPost, "/api/v1/subscription-config/preview?format=surge", body, owner.cookie, owner.csrf)
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "[Proxy Group]") || strings.Contains(preview.Body.String(), "setup-secret") {
		t.Fatalf("preview status=%d body=%s", preview.Code, preview.Body.String())
	}

	updated := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, owner.cookie, owner.csrf)
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), `"revision":2`) {
		t.Fatalf("update status=%d body=%s", updated.Code, updated.Body.String())
	}
	stale := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, owner.cookie, owner.csrf)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "REVISION_CONFLICT") {
		t.Fatalf("stale status=%d body=%s", stale.Code, stale.Body.String())
	}

	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs WHERE action='subscription.config.update' AND outcome='SUCCESS'`).Scan(&details); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(details, "example.com") || strings.Contains(details, "Team Subscription") || !strings.Contains(details, `"revision":2`) {
		t.Fatalf("audit details are not bounded metadata: %s", details)
	}

	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-config", "viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	viewer := e.loginAs(t, "viewer-config", "viewer correct horse battery")
	if response := e.do(t, http.MethodGet, "/api/v1/subscription-config", nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user get status=%d, want 403", response.Code)
	}
	for _, request := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/subscription-config"},
		{http.MethodPost, "/api/v1/subscription-config/validate"},
		{http.MethodPost, "/api/v1/subscription-config/preview?format=clash"},
	} {
		if response := e.do(t, request.method, request.path, body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
			t.Fatalf("viewer %s %s status=%d", request.method, request.path, response.Code)
		}
	}
}

func TestSubscriptionConfigRejectsUnknownFieldsAndRequiresCSRF(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)
	valid := validSubscriptionConfigBody(1)
	valid["arbitrary_template"] = "secret"
	body, _ := json.Marshal(valid)
	if response := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, owner.cookie, owner.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d body=%s", response.Code, response.Body.String())
	}
	delete(valid, "arbitrary_template")
	body, _ = json.Marshal(valid)
	if response := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, owner.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status=%d body=%s", response.Code, response.Body.String())
	}
}
