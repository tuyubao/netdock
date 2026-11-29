package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"netdock/internal/auth"
)

func errorCode(recorder *httptest.ResponseRecorder) string {
	var parsed struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &parsed)
	return parsed.Error.Code
}

func errorMessage(recorder *httptest.ResponseRecorder) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &parsed)
	return parsed.Error.Message
}

func subscriptionUserID(t *testing.T, e *apiEnv) string {
	t.Helper()
	users, err := e.userRepo.ListUsers(context.Background(), "node-1")
	if err != nil || len(users) == 0 {
		t.Fatalf("list users: %v, %d", err, len(users))
	}
	return users[0].ID
}

func publishSubscriptionEndpoint(t *testing.T, e *apiEnv, login loginResult) {
	t.Helper()
	response := e.do(t, http.MethodPatch, "/api/v1/nodes/node-1",
		[]byte(`{"advertised_host":"edge.example.com"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("advertised host status = %d, body = %s", response.Code, response.Body.String())
	}
	response = e.do(t, http.MethodPatch, "/api/v1/inbounds/ib-1",
		[]byte(`{"expected_revision":1,"advertised_port":443}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("advertised port status = %d, body = %s", response.Code, response.Body.String())
	}
}

type createdSubscription struct {
	Token        string `json:"token"`
	URL          string `json:"url"`
	URLComplete  bool   `json:"url_complete"`
	Subscription struct {
		ID      string `json:"id"`
		UserID  string `json:"user_id"`
		Revoked *int64 `json:"revoked_at_ms"`
	} `json:"subscription"`
}

func TestSubscriptionLifecycleAndPublicFormats(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	userID := subscriptionUserID(t, e)
	publishSubscriptionEndpoint(t, e, login)

	body, _ := json.Marshal(map[string]any{"user_id": userID, "label": "phone"})
	response := e.do(t, http.MethodPost, "/api/v1/subscriptions", body, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", response.Code, response.Body.String())
	}
	var created createdSubscription
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("parse created: %v", err)
	}
	if created.Token == "" || created.Subscription.ID == "" || !created.URLComplete ||
		!strings.HasPrefix(created.URL, "https://panel.example.com/s/") {
		t.Fatalf("created = %+v", created)
	}
	if strings.Contains(response.Body.String(), "token_hmac") {
		t.Fatal("the create response exposes the token HMAC")
	}
	var stored string
	if err := e.db.QueryRow(`SELECT token_hmac FROM subscription_tokens WHERE id = ?`,
		created.Subscription.ID).Scan(&stored); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if stored == created.Token {
		t.Fatal("the plaintext token was stored")
	}
	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='subscription.create' AND outcome='SUCCESS'`).Scan(&auditDetails); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(auditDetails, created.Token) || strings.Contains(auditDetails, created.URL) {
		t.Fatalf("the audit leaks the token or URL: %s", auditDetails)
	}

	list := e.do(t, http.MethodGet, "/api/v1/subscriptions?user_id="+userID, nil, login.cookie, "")
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), created.Token) {
		t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
	}
	reveal := e.do(t, http.MethodGet, "/api/v1/subscriptions/"+created.Subscription.ID+"/url", nil, login.cookie, "")
	if reveal.Code != http.StatusOK || !strings.Contains(reveal.Body.String(), created.Token) {
		t.Fatalf("reveal status=%d body=%s", reveal.Code, reveal.Body.String())
	}

	for _, format := range []string{"links", "netdock", "singbox", "clash", "surge"} {
		public := e.do(t, http.MethodGet,
			"/api/v1/subscriptions/public/"+created.Token+"?format="+format, nil, nil, "")
		if public.Code != http.StatusOK {
			t.Fatalf("%s public status = %d, body = %s", format, public.Code, public.Body.String())
		}
		if public.Header().Get("Cache-Control") != "no-store" || public.Header().Get("X-Robots-Tag") != "noindex" {
			t.Fatalf("%s cache headers = %v", format, public.Header())
		}
		if !strings.Contains(public.Body.String(), "edge.example.com") ||
			!strings.Contains(public.Body.String(), "trojan-tls") {
			t.Fatalf("%s body = %s", format, public.Body.String())
		}
		if strings.Contains(public.Body.String(), "0.0.0.0") {
			t.Fatalf("%s leaks the bind address", format)
		}
	}

	preview := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/"+created.Subscription.ID+"/preview?format=links", nil, login.cookie, "")
	if preview.Code != http.StatusOK || !strings.Contains(preview.Body.String(), "trojan://") {
		t.Fatalf("preview status = %d, body = %s", preview.Code, preview.Body.String())
	}
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer", "viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	viewer := e.loginAs(t, "viewer", "viewer correct horse battery")
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/"+created.Subscription.ID+"/preview", nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("viewer preview status = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodPost, "/api/v1/subscriptions",
		body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer create status = %d, want 403", response.Code)
	}

	rotated := e.do(t, http.MethodPost,
		"/api/v1/subscriptions/"+created.Subscription.ID+"/rotate", nil, login.cookie, login.csrf)
	if rotated.Code != http.StatusCreated {
		t.Fatalf("rotate status = %d, body = %s", rotated.Code, rotated.Body.String())
	}
	var rotatedBody createdSubscription
	if err := json.Unmarshal(rotated.Body.Bytes(), &rotatedBody); err != nil {
		t.Fatalf("parse rotate: %v", err)
	}
	if rotatedBody.Token == created.Token {
		t.Fatal("rotation returned the old token")
	}
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/"+created.Token, nil, nil, ""); response.Code != http.StatusNotFound {
		t.Fatalf("old token status = %d, want 404", response.Code)
	}
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/"+rotatedBody.Token, nil, nil, ""); response.Code != http.StatusOK {
		t.Fatalf("new token status = %d, want 200", response.Code)
	}

	if response := e.do(t, http.MethodDelete,
		"/api/v1/subscriptions/"+rotatedBody.Subscription.ID, nil, login.cookie, login.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/"+rotatedBody.Subscription.ID+"/url", nil, login.cookie, ""); response.Code != http.StatusNotFound {
		t.Fatalf("revoked reveal status = %d, body = %s", response.Code, response.Body.String())
	}
	revoked := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/"+rotatedBody.Token, nil, nil, "")
	unknown := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/obviously-not-a-token", nil, nil, "")
	if revoked.Code != http.StatusNotFound || unknown.Code != http.StatusNotFound ||
		errorCode(revoked) != errorCode(unknown) || errorMessage(revoked) != errorMessage(unknown) {
		t.Fatalf("revoked/unknown differ: %d %s / %d %s", revoked.Code, revoked.Body.String(),
			unknown.Code, unknown.Body.String())
	}
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/"+rotatedBody.Token+"?format=bogus", nil, nil, ""); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid format status = %d", response.Code)
	}
}

func TestSubscriptionLandingAndRefreshUseCurrentConfigRevision(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	userID := subscriptionUserID(t, e)
	publishSubscriptionEndpoint(t, e, login)
	body, _ := json.Marshal(map[string]any{"user_id": userID, "label": "refresh"})
	response := e.do(t, http.MethodPost, "/api/v1/subscriptions", body, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", response.Code, response.Body.String())
	}
	var created createdSubscription
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	landing := e.do(t, http.MethodGet, "/s/"+created.Token, nil, nil, "")
	if landing.Code != http.StatusFound || landing.Header().Get("Location") != "/" {
		t.Fatalf("landing status=%d location=%q body=%s", landing.Code, landing.Header().Get("Location"), landing.Body.String())
	}
	if landing.Header().Get("Referrer-Policy") != "no-referrer" || landing.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("landing security headers: referrer=%q cache=%q", landing.Header().Get("Referrer-Policy"), landing.Header().Get("Cache-Control"))
	}

	before := e.do(t, http.MethodGet, "/api/v1/subscriptions/public/"+created.Token+"?format=clash", nil, nil, "")
	if before.Code != http.StatusOK || before.Header().Get("X-NetDock-Config-Revision") != "1" || strings.Contains(before.Body.String(), "DOMAIN-SUFFIX,example.org") {
		t.Fatalf("before status=%d revision=%q body=%s", before.Code, before.Header().Get("X-NetDock-Config-Revision"), before.Body.String())
	}
	config := validSubscriptionConfigBody(1)
	config["rules"] = []map[string]any{{"id": "refresh-rule", "enabled": true, "type": "domain_suffix", "value": "example.org", "policy": "group-auto", "no_resolve": false, "position": 0}}
	body, _ = json.Marshal(config)
	updated := e.do(t, http.MethodPut, "/api/v1/subscription-config", body, login.cookie, login.csrf)
	if updated.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updated.Code, updated.Body.String())
	}
	after := e.do(t, http.MethodGet, "/api/v1/subscriptions/public/"+created.Token+"?format=clash", nil, nil, "")
	if after.Code != http.StatusOK || after.Header().Get("X-NetDock-Config-Revision") != "2" || !strings.Contains(after.Body.String(), "DOMAIN-SUFFIX,example.org,AUTO") {
		t.Fatalf("after status=%d revision=%q body=%s", after.Code, after.Header().Get("X-NetDock-Config-Revision"), after.Body.String())
	}
	if after.Header().Get("Cache-Control") != "no-store" || after.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("format cache headers=%v", after.Header())
	}
}

func TestPortalSubscriptionsReturnsRecoverableCurrentURLsAndCreationTime(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	created := e.do(t, http.MethodPost, "/api/v1/portal/subscriptions", []byte(`{"label":"default"}`), login.cookie, login.csrf)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	withoutCSRF := e.do(t, http.MethodPost, "/api/v1/portal/subscriptions/current", nil, login.cookie, "")
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("current subscription without CSRF status = %d, want 403: %s", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	current := e.do(t, http.MethodPost, "/api/v1/portal/subscriptions/current", nil, login.cookie, login.csrf)
	if current.Code != http.StatusOK {
		t.Fatalf("current status=%d body=%s", current.Code, current.Body.String())
	}
	var body struct {
		Current *struct {
			CreatedAtMs int64             `json:"created_at_ms"`
			URLs        map[string]string `json:"urls"`
		} `json:"current"`
	}
	if err := json.Unmarshal(current.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Current == nil || body.Current.CreatedAtMs == 0 ||
		!strings.Contains(body.Current.URLs["clash"], "format=clash") ||
		!strings.Contains(body.Current.URLs["surge"], "format=surge") ||
		!strings.Contains(body.Current.URLs["v2ray"], "format=v2ray") {
		t.Fatalf("current body=%s", current.Body.String())
	}
}

func TestSubscriptionPublicHidesInactiveUserAndRateLimits(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	userID := subscriptionUserID(t, e)
	publishSubscriptionEndpoint(t, e, login)
	body, _ := json.Marshal(map[string]any{"user_id": userID})
	response := e.do(t, http.MethodPost, "/api/v1/subscriptions", body, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status = %d", response.Code)
	}
	var created createdSubscription
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE users SET status='SUSPENDED'`); err != nil {
		t.Fatal(err)
	}
	if response := e.do(t, http.MethodGet,
		"/api/v1/subscriptions/public/"+created.Token, nil, nil, ""); response.Code != http.StatusNotFound {
		t.Fatalf("suspended public status = %d, want 404", response.Code)
	}

	// Every request counts against the default 30/minute address limit, so a
	// bounded burst must eventually be rejected without a token oracle.
	rateLimited := false
	for index := 0; index < 40; index++ {
		response := e.do(t, http.MethodGet, "/api/v1/subscriptions/public/probe", nil, nil, "")
		if response.Code == http.StatusTooManyRequests {
			rateLimited = true
			break
		}
	}
	if !rateLimited {
		t.Fatal("the public subscription endpoint was not rate limited")
	}
}

func TestNodeUpdateRejectsNonPublicHosts(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	for _, host := range []string{"0.0.0.0", "127.0.0.1", "localhost", "http://example.com", "not a host"} {
		body, _ := json.Marshal(map[string]string{"advertised_host": host})
		response := e.do(t, http.MethodPatch, "/api/v1/nodes/node-1", body, login.cookie, login.csrf)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("host %q status = %d, want 400", host, response.Code)
		}
	}
	body, _ := json.Marshal(map[string]string{"advertised_host": ""})
	response := e.do(t, http.MethodPatch, "/api/v1/nodes/node-1", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("clear host status = %d, body = %s", response.Code, response.Body.String())
	}
}
