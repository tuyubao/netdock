package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"netdock/internal/auth"
	"netdock/internal/monitoring"
)

func TestNodeScopedReadsNeverLeakAnotherNode(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if _, err := e.db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		VALUES ('node-2','node-2','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-2','node-2','other','trojan',1,'127.0.0.1',9443,'{}','{"enabled":true,"serverName":"other.example.com"}',0,0)`); err != nil {
		t.Fatal(err)
	}
	inbounds := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/inbounds", nil, login.cookie, "")
	if inbounds.Code != http.StatusOK || !strings.Contains(inbounds.Body.String(), "ib-1") || strings.Contains(inbounds.Body.String(), "ib-2") {
		t.Fatalf("node-1 inbounds = %d %s", inbounds.Code, inbounds.Body.String())
	}
	if response := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/inbounds/ib-2", nil, login.cookie, ""); response.Code != http.StatusNotFound {
		t.Fatalf("cross-node inbound status = %d, want 404", response.Code)
	}
	users := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/users", nil, login.cookie, "")
	if users.Code != http.StatusOK || !strings.Contains(users.Body.String(), "alice") {
		t.Fatalf("node-1 users = %d %s", users.Code, users.Body.String())
	}

	if err := e.monitor.Reconcile(context.Background(), "CORE", "node-1", []monitoring.Signal{{
		Fingerprint: "core:node-1:process", Kind: "CORE", Severity: monitoring.SeverityCritical,
		Title: "node one event", NodeID: "node-1", ResourceType: "node", ResourceID: "node-1",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := e.monitor.Reconcile(context.Background(), "CORE", "node-2", []monitoring.Signal{{
		Fingerprint: "core:node-2:process", Kind: "CORE", Severity: monitoring.SeverityCritical,
		Title: "node two event", NodeID: "node-2", ResourceType: "node", ResourceID: "node-2",
	}}); err != nil {
		t.Fatal(err)
	}
	events := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/events", nil, login.cookie, "")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), "node one event") ||
		strings.Contains(events.Body.String(), "node two event") {
		t.Fatalf("node-1 events = %d %s", events.Code, events.Body.String())
	}

	if _, err := e.adminRepo.CreateWithRole(context.Background(), "viewer-scope",
		"viewer correct horse battery", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	viewer := e.loginAs(t, "viewer-scope", "viewer correct horse battery")
	if response := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/inbounds", nil, viewer.cookie, ""); response.Code != http.StatusOK {
		t.Fatalf("viewer scoped read = %d", response.Code)
	}
}
