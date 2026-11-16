package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/auth"
)

func apiAgentCSR(t *testing.T, nodeID string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := url.Parse(agentproto.NodeURI(nodeID))
	der, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: nodeID}, URIs: []*url.URL{uri}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

type controlNodeResponse struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AgentStatus  string `json:"agent_status"`
	AgentManaged bool   `json:"agent_managed"`
}

func TestControlNodeEnrollmentAndCertificateAPIs(t *testing.T) {
	e := newAPIEnv(t)
	owner := e.login(t)
	response := e.do(t, http.MethodPost, "/api/v2/nodes",
		[]byte(`{"name":"edge-2","advertised_host":"edge2.example.com"}`), owner.cookie, owner.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create node status = %d, body = %s", response.Code, response.Body.String())
	}
	var node controlNodeResponse
	if err := json.Unmarshal(response.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}
	if node.ID == "" || node.Name != "edge-2" {
		t.Fatalf("node = %+v", node)
	}
	if response := e.do(t, http.MethodPost, "/api/v2/nodes",
		[]byte(`{"name":"edge-2"}`), owner.cookie, owner.csrf); response.Code != http.StatusConflict {
		t.Fatalf("duplicate node status = %d", response.Code)
	}
	if response := e.do(t, http.MethodPatch, "/api/v2/nodes/"+node.ID,
		[]byte(`{"advertised_host":"new.example.com"}`), owner.cookie, owner.csrf); response.Code != http.StatusOK {
		t.Fatalf("update node status = %d, body = %s", response.Code, response.Body.String())
	}

	response = e.do(t, http.MethodPost, "/api/v2/nodes/"+node.ID+"/enrollment-tokens",
		[]byte(`{"label":"first","ttl_seconds":600}`), owner.cookie, owner.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("enrollment create status = %d, body = %s", response.Code, response.Body.String())
	}
	var enrollment struct {
		Token      string `json:"token"`
		Enrollment struct {
			ID string `json:"id"`
		} `json:"enrollment"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &enrollment); err != nil {
		t.Fatal(err)
	}
	if len(enrollment.Token) < 40 || enrollment.Enrollment.ID == "" {
		t.Fatalf("enrollment = %+v", enrollment)
	}
	list := e.do(t, http.MethodGet, "/api/v2/nodes/"+node.ID+"/enrollment-tokens", nil, owner.cookie, "")
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), enrollment.Token) {
		t.Fatalf("enrollment list = %d %s", list.Code, list.Body.String())
	}
	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='agent.enrollment.create' AND outcome='SUCCESS'`).Scan(&auditDetails); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditDetails, enrollment.Token) {
		t.Fatalf("enrollment audit leaks the token: %s", auditDetails)
	}
	if response := e.do(t, http.MethodDelete,
		"/api/v2/nodes/"+node.ID+"/enrollment-tokens/"+enrollment.Enrollment.ID, nil,
		owner.cookie, owner.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("revoke enrollment status = %d", response.Code)
	}

	// Issue a certificate through the same service, then exercise the API.
	token, plaintext, err := e.enrollment.CreateToken(context.Background(), node.ID, "", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = token
	bundle, err := e.enrollment.Enroll(context.Background(), node.ID, plaintext, apiAgentCSR(t, node.ID))
	if err != nil {
		t.Fatalf("enroll fixture: %v", err)
	}
	certs := e.do(t, http.MethodGet, "/api/v2/nodes/"+node.ID+"/certificates", nil, owner.cookie, "")
	if certs.Code != http.StatusOK || !strings.Contains(certs.Body.String(), bundle.Serial) {
		t.Fatalf("certificates = %d %s", certs.Code, certs.Body.String())
	}
	if response := e.do(t, http.MethodPost,
		"/api/v2/nodes/"+node.ID+"/certificates/"+bundle.Serial+"/revoke", nil,
		owner.cookie, owner.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("revoke certificate status = %d, body = %s", response.Code, response.Body.String())
	}
	nodes := e.do(t, http.MethodGet, "/api/v2/nodes", nil, owner.cookie, "")
	if nodes.Code != http.StatusOK || !strings.Contains(nodes.Body.String(), `"agent_status":"REVOKED"`) ||
		!strings.Contains(nodes.Body.String(), `"control_mode":false`) {
		t.Fatalf("revoked node status = %d %s", nodes.Code, nodes.Body.String())
	}
	if response := e.do(t, http.MethodDelete, "/api/v2/nodes/"+node.ID, nil, owner.cookie, owner.csrf); response.Code != http.StatusNoContent {
		t.Fatalf("delete node status = %d, body = %s", response.Code, response.Body.String())
	}
	if response := e.do(t, http.MethodGet, "/api/v2/nodes/"+node.ID+"/commands", nil, owner.cookie, ""); response.Code != http.StatusOK {
		t.Fatalf("commands status = %d", response.Code)
	}
}

func TestControlAPIsRespectRBAC(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "admin-v2",
		"admin correct horse battery", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-v2",
		"viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	admin := e.loginAs(t, "admin-v2", "admin correct horse battery")
	viewer := e.loginAs(t, "viewer-v2", "viewer correct horse battery")
	body := []byte(`{"name":"forbidden-node"}`)
	if response := e.do(t, http.MethodPost, "/api/v2/nodes", body, admin.cookie, admin.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("admin create node status = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodPost, "/api/v2/nodes", body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer create node status = %d, want 403", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v2/nodes", nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user list nodes status = %d, want 403", response.Code)
	}
}
