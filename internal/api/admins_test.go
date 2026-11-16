package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"netdock/internal/auth"
	"netdock/internal/operations"
)

func createAdmin(t *testing.T, e *apiEnv, username string, role auth.Role) *auth.Admin {
	t.Helper()
	admin, err := e.adminRepo.CreateWithRole(context.Background(), username, "correct horse battery staple", role)
	if err != nil {
		t.Fatalf("create %s: %v", username, err)
	}
	return admin
}

func TestLoginAndMeReturnTheAdministratorRole(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	var loginBody struct {
		Admin struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"admin"`
	}
	response := e.do(t, http.MethodPost, "/api/v1/auth/login",
		[]byte(`{"username":"admin","password":"correct horse battery staple"}`), nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("login status = %d", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &loginBody); err != nil {
		t.Fatalf("parse login: %v", err)
	}
	if loginBody.Admin.Role != "OWNER" || loginBody.Admin.Username != "admin" {
		t.Fatalf("login admin = %+v", loginBody.Admin)
	}
	response = e.do(t, http.MethodGet, "/api/v1/auth/me", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("me status = %d", response.Code)
	}
	var me struct {
		Role  string `json:"role"`
		Admin struct {
			Role string `json:"role"`
		} `json:"admin"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &me); err != nil {
		t.Fatalf("parse me: %v", err)
	}
	if me.Role != "OWNER" || me.Admin.Role != "OWNER" {
		t.Fatalf("me roles = %+v", me)
	}
}

func TestUserAndAdminAuthorizationMatrix(t *testing.T) {
	e := newAPIEnv(t)
	createAdmin(t, e, "viewer", auth.RoleViewer)
	createAdmin(t, e, "operator", auth.RoleAdmin)
	viewerLogin := e.loginAs(t, "viewer", "correct horse battery staple")
	adminLogin := e.loginAs(t, "operator", "correct horse battery staple")
	ownerLogin := e.login(t)

	if response := e.do(t, http.MethodGet, "/api/v1/users", nil, viewerLogin.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user management read = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/audit-logs", nil, viewerLogin.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user audit read = %d, want 403", response.Code)
	}
	inboundBody := []byte(`{"node_id":"node-1","tag":"viewer-denied","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":10444,"enabled":true,
		"tls":{"server_name":"example.com","certificate_ref":"example.com.crt","key_ref":"example.com.key"}}`)
	if response := e.do(t, http.MethodPost, "/api/v1/inbounds", inboundBody, viewerLogin.cookie, viewerLogin.csrf); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), "FORBIDDEN") {
		t.Fatalf("user mutation = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodGet, "/api/v1/config/draft?node_id=node-1", nil, viewerLogin.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("viewer draft read = %d, want 403", response.Code)
	}

	e.operator.restartResult = &operations.RestartResult{NodeID: "node-1", Running: true, Outcome: "COMPLETED"}
	if response := e.do(t, http.MethodPost, "/api/v1/runtime/restart", []byte(`{"node_id":"node-1"}`),
		adminLogin.cookie, adminLogin.csrf); response.Code != http.StatusOK {
		t.Fatalf("admin restart = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodGet, "/api/v1/admins", nil, adminLogin.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("admin admin-list = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodPost, "/api/v1/config/rollback",
		[]byte(`{"node_id":"node-1","revision_id":"rev-1"}`), adminLogin.cookie, adminLogin.csrf); response.Code != http.StatusOK {
		t.Fatalf("admin rollback = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodGet, "/api/v1/config/draft?node_id=node-1", nil, adminLogin.cookie, ""); response.Code != http.StatusNotFound {
		t.Fatalf("admin draft read = %d, want 404 (allowed read)", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/admins", nil, ownerLogin.cookie, ""); response.Code != http.StatusOK {
		t.Fatalf("owner admin-list = %d, want 200", response.Code)
	}
}

func TestOwnerCreatesChangesAndDeletesAdminsWithAudit(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	createBody := []byte(`{"username":"new-user","password":"correct horse battery staple","role":"USER"}`)
	response := e.do(t, http.MethodPost, "/api/v1/admins", createBody, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create admin status = %d, body = %s", response.Code, response.Body.String())
	}
	var created struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("parse created: %v", err)
	}
	if created.Role != "USER" || created.Username != "new-user" {
		t.Fatalf("created = %+v", created)
	}
	if strings.Contains(response.Body.String(), "password_hash") || strings.Contains(response.Body.String(), "correct horse") {
		t.Fatalf("the admin response leaks a password: %s", response.Body.String())
	}

	response = e.do(t, http.MethodPatch, "/api/v1/admins/"+created.ID,
		[]byte(`{"role":"ADMIN"}`), login.cookie, login.csrf)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"role":"ADMIN"`) {
		t.Fatalf("update role status = %d, body = %s", response.Code, response.Body.String())
	}
	response = e.do(t, http.MethodDelete, "/api/v1/admins/"+created.ID, nil, login.cookie, login.csrf)
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete admin status = %d, body = %s", response.Code, response.Body.String())
	}

	var audits int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action IN ('admin.create','admin.update_role','admin.delete') AND outcome='SUCCESS'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 3 {
		t.Fatalf("admin audit records = %d, want 3", audits)
	}
	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='admin.update_role' ORDER BY created_at_ms DESC LIMIT 1`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(details, "correct horse") {
		t.Fatalf("the role audit leaks the password: %s", details)
	}
}

func TestTheLastOwnerCannotBeDeletedOrDemoted(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	owner, err := e.adminRepo.Find(context.Background(), e.mustAdminID(t))
	if err != nil {
		t.Fatalf("find owner: %v", err)
	}
	response := e.do(t, http.MethodPatch, "/api/v1/admins/"+owner.ID,
		[]byte(`{"role":"ADMIN"}`), login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "LAST_OWNER") {
		t.Fatalf("last owner demotion = %d, body = %s", response.Code, response.Body.String())
	}
	response = e.do(t, http.MethodDelete, "/api/v1/admins/"+owner.ID, nil, login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "LAST_OWNER") {
		t.Fatalf("last owner delete = %d, body = %s", response.Code, response.Body.String())
	}
	var owners int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM admins WHERE role='OWNER'`).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("owner count = %d, want 1", owners)
	}
}

func (e *apiEnv) mustAdminID(t *testing.T) string {
	t.Helper()
	var id string
	if err := e.db.QueryRow(`SELECT id FROM admins WHERE username = ?`, e.adminName).Scan(&id); err != nil {
		t.Fatalf("read owner id: %v", err)
	}
	return id
}

func TestRoleChangeAppliesToAnExistingSession(t *testing.T) {
	e := newAPIEnv(t)
	viewer := createAdmin(t, e, "promoted", auth.RoleViewer)
	viewerLogin := e.loginAs(t, "promoted", "correct horse battery staple")
	ownerLogin := e.login(t)
	e.operator.restartResult = &operations.RestartResult{NodeID: "node-1", Running: true, Outcome: "COMPLETED"}

	if response := e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1"}`), viewerLogin.cookie, viewerLogin.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer restart = %d, want 403", response.Code)
	}
	response := e.do(t, http.MethodPatch, "/api/v1/admins/"+viewer.ID,
		[]byte(`{"role":"ADMIN"}`), ownerLogin.cookie, ownerLogin.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("promote status = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1"}`), viewerLogin.cookie, viewerLogin.csrf); response.Code != http.StatusOK {
		t.Fatalf("promoted restart = %d, body = %s", response.Code, response.Body.String())
	}
	response = e.do(t, http.MethodPatch, "/api/v1/admins/"+viewer.ID,
		[]byte(`{"role":"USER"}`), ownerLogin.cookie, ownerLogin.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("demote status = %d", response.Code)
	}
	if response := e.do(t, http.MethodPost, "/api/v1/runtime/restart",
		[]byte(`{"node_id":"node-1"}`), viewerLogin.cookie, viewerLogin.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("demoted restart = %d, want 403", response.Code)
	}
}
