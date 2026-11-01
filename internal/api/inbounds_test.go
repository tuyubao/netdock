package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type inboundResponse struct {
	ID            string `json:"id"`
	NodeID        string `json:"node_id"`
	Tag           string `json:"tag"`
	Protocol      string `json:"protocol"`
	Enabled       bool   `json:"enabled"`
	ListenAddress string `json:"listen_address"`
	ListenPort    uint32 `json:"listen_port"`
	Revision      int64  `json:"revision"`
	Generation    int64  `json:"desired_generation"`
	TLS           struct {
		ServerName     string   `json:"server_name"`
		CertificateRef string   `json:"certificate_ref"`
		KeyRef         string   `json:"key_ref"`
		ALPN           []string `json:"alpn"`
	} `json:"tls"`
}

func TestCreateInboundIsAuthenticatedFencedAndPathFree(t *testing.T) {
	e := newAPIEnv(t)
	body := []byte(`{"node_id":"node-1","tag":"vless-tls","protocol":"VLESS",
		"listen_address":"0.0.0.0","listen_port":9443,"enabled":true,
		"tls":{"server_name":"example.com","certificate_ref":"example.com.crt",
		       "key_ref":"example.com.key","alpn":["h2"]}}`)

	if response := e.do(t, http.MethodPost, "/api/v1/inbounds", body, nil, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated create status = %d, want 401", response.Code)
	}
	login := e.login(t)
	if response := e.do(t, http.MethodPost, "/api/v1/inbounds", body, login.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("create without CSRF status = %d, want 403", response.Code)
	}
	response := e.do(t, http.MethodPost, "/api/v1/inbounds", body, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), e.tlsDir) ||
		strings.Contains(response.Body.String(), "certificateFile") ||
		strings.Contains(response.Body.String(), "certificate_file") {
		t.Fatalf("the response leaks TLS paths: %s", response.Body.String())
	}
	var created inboundResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("parse create: %v", err)
	}
	if created.Tag != "vless-tls" || created.Protocol != "VLESS" || created.Revision != 1 || created.Generation == 0 {
		t.Fatalf("created = %+v", created)
	}
	if created.TLS.CertificateRef != "example.com.crt" || created.TLS.KeyRef != "example.com.key" {
		t.Fatalf("TLS refs = %+v", created.TLS)
	}

	var details string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='inbound.create' AND outcome='SUCCESS'`).Scan(&details); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if strings.Contains(details, e.tlsDir) || strings.Contains(details, "BEGIN") {
		t.Fatalf("the audit record leaks TLS material: %s", details)
	}
	var auditCount int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action='inbound.create' AND outcome='SUCCESS'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("inbound create audit records = %d, want exactly 1", auditCount)
	}

	list := e.do(t, http.MethodGet, "/api/v1/inbounds?node_id=node-1", nil, login.cookie, "")
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d", list.Code)
	}
	if strings.Contains(list.Body.String(), e.tlsDir) {
		t.Fatalf("the list leaks a filesystem path: %s", list.Body.String())
	}
}

func TestInboundMutationsRejectSmuggledFields(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	for _, body := range []string{
		`{"node_id":"node-1","tag":"t","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":8443,
		  "tls":{"certificate_ref":"example.com.crt","key_ref":"example.com.key"},"command":"systemctl restart xray"}`,
		`{"node_id":"node-1","tag":"t","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":8443,
		  "tls":{"certificate_ref":"/etc/ssl/cert.pem","key_ref":"example.com.key"}}`,
		`{"node_id":"node-1","tag":"t","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":8443,
		  "tls":{"certificate_ref":"example.com.crt","key_ref":"example.com.key","certificateFile":"/etc/ssl/cert.pem"}}`,
		`{"node_id":"node-1","tag":"t","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":8443,
		  "tls":{"certificate_ref":"example.com.crt","key_ref":"example.com.key"},"systemd_unit":"xray.service"}`,
	} {
		if response := e.do(t, http.MethodPost, "/api/v1/inbounds", []byte(body), login.cookie, login.csrf); response.Code != http.StatusBadRequest {
			t.Fatalf("smuggled inbound status = %d, body = %s", response.Code, response.Body.String())
		}
	}
	var count int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM inbounds WHERE tag='t'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("a rejected request created %d inbounds", count)
	}
}

func TestUpdateAndDeleteInboundReturnConflictsTruthfully(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	created := e.createInbound(t, login, "trojan-api-tls", 10443)
	if response := e.do(t, http.MethodPatch, "/api/v1/inbounds/"+created.ID,
		[]byte(`{"tag":"renamed"}`), login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("update without expected_revision status = %d, want 400", response.Code)
	}
	stale := `{"expected_revision":99,"tag":"renamed"}`
	if response := e.do(t, http.MethodPatch, "/api/v1/inbounds/"+created.ID,
		[]byte(stale), login.cookie, login.csrf); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "REVISION_CONFLICT") {
		t.Fatalf("stale update status = %d, body = %s", response.Code, response.Body.String())
	}
	valid := `{"expected_revision":1,"tag":"renamed"}`
	response := e.do(t, http.MethodPatch, "/api/v1/inbounds/"+created.ID,
		[]byte(valid), login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", response.Code, response.Body.String())
	}
	if _, err := e.db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES ('u-inuse','alice','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO user_credentials
		(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext, secret_nonce,
		 key_version, desired_present, sync_state, generation, created_at_ms, updated_at_ms)
		VALUES ('c-inuse','u-inuse',?,'trojan','nd:inuse',x'00',x'00',1,0,'IN_SYNC',1,0,0)`, created.ID); err != nil {
		t.Fatal(err)
	}
	response = e.do(t, http.MethodDelete,
		"/api/v1/inbounds/"+created.ID+"?expected_revision=2", nil, login.cookie, login.csrf)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "INBOUND_IN_USE") {
		t.Fatalf("referenced delete status = %d, body = %s", response.Code, response.Body.String())
	}
	if _, err := e.db.Exec(`DELETE FROM user_credentials WHERE id='c-inuse'`); err != nil {
		t.Fatal(err)
	}
	response = e.do(t, http.MethodDelete,
		"/api/v1/inbounds/"+created.ID+"?expected_revision=2", nil, login.cookie, login.csrf)
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, body = %s", response.Code, response.Body.String())
	}
	var failed int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM audit_logs
		WHERE action='inbound.delete' AND outcome='FAILURE'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 1 {
		t.Fatalf("failed delete audit records = %d, want 1", failed)
	}
}

func (e *apiEnv) createInbound(t *testing.T, login loginResult, tag string, port uint32) inboundResponse {
	t.Helper()
	body := []byte(`{"node_id":"node-1","tag":"` + tag + `","protocol":"TROJAN",
		"listen_address":"0.0.0.0","listen_port":` + itoa(port) + `,"enabled":true,
		"tls":{"server_name":"example.com","certificate_ref":"example.com.crt",
		       "key_ref":"example.com.key","alpn":["h2"]}}`)
	response := e.do(t, http.MethodPost, "/api/v1/inbounds", body, login.cookie, login.csrf)
	if response.Code != http.StatusCreated {
		t.Fatalf("create inbound status = %d, body = %s", response.Code, response.Body.String())
	}
	var created inboundResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("parse inbound: %v", err)
	}
	return created
}

func itoa(value uint32) string {
	if value == 0 {
		return "0"
	}
	var digits [10]byte
	index := len(digits)
	for value > 0 {
		index--
		digits[index] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[index:])
}
