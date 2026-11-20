package api

import (
	"context"
	"encoding/json"
	"fmt"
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
		"clash": map[string]any{"mode": "rule", "log_level": "info", "ipv6": false, "allow_lan": false, "bind_address": "*", "dns": map[string]any{"enabled": true, "ipv6": false, "enhanced_mode": "fake-ip", "nameservers": []string{"https://dns.alidns.com/dns-query"}, "fallback_nameservers": []string{}, "default_nameservers": []string{"223.5.5.5"}, "proxy_nameservers": []string{}, "fake_ip_range": "198.18.0.1/16", "fake_ip_filter": []string{"*.lan"}, "respect_rules": false}},
		"surge": map[string]any{"log_level": "info", "dns_servers": []string{"system"}, "skip_proxy": []string{}, "ipv6": false, "proxy_test_url": "https://proxy.example/", "internet_test_url": "", "test_timeout_seconds": 5},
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
	for _, format := range []string{"links", "singbox", "netdock"} {
		preview = e.do(t, http.MethodPost, "/api/v1/subscription-config/preview?format="+format, body, owner.cookie, owner.csrf)
		if preview.Code != http.StatusOK || preview.Body.Len() == 0 {
			t.Fatalf("%s preview status=%d body=%s", format, preview.Code, preview.Body.String())
		}
	}

	updated := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, owner.cookie, owner.csrf)
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), `"revision":2`) || !strings.Contains(updated.Body.String(), `"proxy_test_url":"https://proxy.example/"`) {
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

func TestSubscriptionConfigSourceRenderParseAndProtection(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)
	config := validSubscriptionConfigBody(1)
	body, _ := json.Marshal(config)
	rendered := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/render?format=clash", body, owner.cookie, owner.csrf)
	if rendered.Code != http.StatusOK || !strings.Contains(rendered.Body.String(), `mixed-port: 7890`) || !strings.Contains(rendered.Body.String(), `NETDOCK_MANAGED`) {
		t.Fatalf("render status=%d body=%s", rendered.Code, rendered.Body.String())
	}
	var sourceBody struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(rendered.Body.Bytes(), &sourceBody); err != nil {
		t.Fatal(err)
	}
	sourceBody.Source = strings.Replace(sourceBody.Source, "mixed-port: 7890", "mixed-port: 7891", 1)
	parseBody, _ := json.Marshal(map[string]any{"config": config, "source": sourceBody.Source})
	parsed := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/parse?format=clash", parseBody, owner.cookie, owner.csrf)
	if parsed.Code != http.StatusOK || !strings.Contains(parsed.Body.String(), `"valid":true`) || !strings.Contains(parsed.Body.String(), `"clash_mixed_port":7891`) {
		t.Fatalf("parse status=%d body=%s", parsed.Code, parsed.Body.String())
	}
	protectedBody, _ := json.Marshal(map[string]any{"config": config, "source": "mixed-port: 7890\nproxies:\n  - name: injected\n"})
	protected := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/parse?format=clash", protectedBody, owner.cookie, owner.csrf)
	if protected.Code != http.StatusOK || !strings.Contains(protected.Body.String(), `"valid":false`) || !strings.Contains(protected.Body.String(), `"code":"managed"`) {
		t.Fatalf("protected status=%d body=%s", protected.Code, protected.Body.String())
	}
	malformedBody, _ := json.Marshal(map[string]any{"config": config, "source": "mixed-port: [\n"})
	malformed := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/parse?format=clash", malformedBody, owner.cookie, owner.csrf)
	if malformed.Code != http.StatusOK || !strings.Contains(malformed.Body.String(), `"valid":false`) || !strings.Contains(malformed.Body.String(), `"line":1`) || !strings.Contains(malformed.Body.String(), `"code":"syntax"`) {
		t.Fatalf("malformed status=%d body=%s", malformed.Code, malformed.Body.String())
	}
	unknown := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/render?format=links", body, owner.cookie, owner.csrf)
	if unknown.Code != http.StatusBadRequest || !strings.Contains(unknown.Body.String(), "INVALID_FORMAT") {
		t.Fatalf("unknown status=%d body=%s", unknown.Code, unknown.Body.String())
	}
}

func TestSubscriptionConfigSourceRenderAcceptsLargeSharedRuleList(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)
	config := validSubscriptionConfigBody(1)
	rules := make([]map[string]any, 375)
	for index := range rules {
		rules[index] = map[string]any{
			"id":         fmt.Sprintf("rule-%d", index),
			"enabled":    true,
			"type":       "domain_suffix",
			"value":      fmt.Sprintf("host-%d.example.com", index),
			"policy":     "group-auto",
			"no_resolve": false,
			"position":   index,
		}
	}
	config["rules"] = rules
	body, _ := json.Marshal(config)

	response := e.do(t, http.MethodPost, "/api/v1/subscription-config/source/render?format=surge", body, owner.cookie, owner.csrf)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "DOMAIN-SUFFIX,host-374.example.com") {
		t.Fatalf("render status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestSubscriptionConfigSourceRequiresOwnerOrAdmin(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-source", "viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	viewer := e.loginAs(t, "viewer-source", "viewer correct horse battery")
	body, _ := json.Marshal(validSubscriptionConfigBody(1))
	for _, path := range []string{"/api/v1/subscription-config/source/render?format=surge", "/api/v1/subscription-config/source/parse?format=surge"} {
		if response := e.do(t, http.MethodPost, path, body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
			t.Fatalf("viewer %s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
}
