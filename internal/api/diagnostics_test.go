package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"netdock/internal/auth"
)

func TestDiagnosticsAcceptOnlyFixedKindsAndControlledTargets(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	if _, err := e.db.Exec(`UPDATE nodes SET advertised_host='127.0.0.1' WHERE id='node-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE inbounds SET advertised_port=? WHERE id='ib-1'`, port); err != nil {
		t.Fatal(err)
	}
	targets := e.do(t, http.MethodGet, "/api/v1/diagnostics/targets", nil, login.cookie, "")
	if targets.Code != http.StatusOK || !strings.Contains(targets.Body.String(), "node-1") {
		t.Fatalf("targets status = %d, body = %s", targets.Code, targets.Body.String())
	}
	body, _ := json.Marshal(map[string]string{"kind": "TCP_CONNECT", "node_id": "node-1", "inbound_id": "ib-1"})
	response := e.do(t, http.MethodPost, "/api/v1/diagnostics", body, login.cookie, login.csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("diagnostic status = %d, body = %s", response.Code, response.Body.String())
	}
	var run struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Kind    string `json:"kind"`
		Results []struct {
			OK   bool   `json:"ok"`
			Code string `json:"code"`
		} `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if run.State != "SUCCEEDED" || run.Kind != "TCP_CONNECT" || len(run.Results) != 1 || !run.Results[0].OK {
		t.Fatalf("run = %+v", run)
	}
	history := e.do(t, http.MethodGet, "/api/v1/diagnostics?node_id=node-1", nil, login.cookie, "")
	if history.Code != http.StatusOK || !strings.Contains(history.Body.String(), run.ID) {
		t.Fatalf("history status = %d, body = %s", history.Code, history.Body.String())
	}
	probe, _ := json.Marshal(map[string]string{"kind": "XRAY_API_PROBE", "node_id": "node-1"})
	if response := e.do(t, http.MethodPost, "/api/v1/diagnostics", probe, login.cookie, login.csrf); response.Code != http.StatusOK {
		t.Fatalf("probe status = %d, body = %s", response.Code, response.Body.String())
	}

	for _, invalid := range []string{
		`{"kind":"SHELL","node_id":"node-1"}`,
		`{"kind":"TCP_CONNECT","node_id":"node-1","host":"evil.example.com"}`,
		`{"kind":"TCP_CONNECT","node_id":"node-1","inbound_id":"missing"}`,
	} {
		if response := e.do(t, http.MethodPost, "/api/v1/diagnostics", []byte(invalid), login.cookie, login.csrf); response.Code != http.StatusBadRequest && response.Code != http.StatusNotFound {
			t.Fatalf("invalid body %s status = %d", invalid, response.Code)
		}
	}
	if _, err := e.db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		VALUES ('node-2','node-2','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-2','node-2','other','trojan',1,'127.0.0.1',1,'{"network":"tcp","security":"tls"}','{}',0,0)`); err != nil {
		t.Fatal(err)
	}
	crossNode, _ := json.Marshal(map[string]string{"kind": "TCP_CONNECT", "node_id": "node-1", "inbound_id": "ib-2"})
	if response := e.do(t, http.MethodPost, "/api/v1/diagnostics", crossNode, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("cross-node diagnostic status = %d", response.Code)
	}

	var auditDetails string
	if err := e.db.QueryRow(`SELECT details_json FROM audit_logs
		WHERE action='diagnostic.run' AND outcome='SUCCESS' LIMIT 1`).Scan(&auditDetails); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if !strings.Contains(auditDetails, run.ID) || !strings.Contains(auditDetails, "TCP_CONNECT") {
		t.Fatalf("audit details = %s", auditDetails)
	}
}

func TestDiagnosticsAreReadOnlyForViewers(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-diag",
		"viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	viewer := e.loginAs(t, "viewer-diag", "viewer correct horse battery")
	body, _ := json.Marshal(map[string]string{"kind": "XRAY_API_PROBE", "node_id": "node-1"})
	if response := e.do(t, http.MethodPost, "/api/v1/diagnostics", body, viewer.cookie, viewer.csrf); response.Code != http.StatusForbidden {
		t.Fatalf("viewer diagnostic status = %d", response.Code)
	}
	if response := e.do(t, http.MethodGet, "/api/v1/diagnostics/targets", nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user targets status = %d, want 403", response.Code)
	}
}
