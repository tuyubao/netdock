package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/auth"
	"netdock/internal/control"
	"netdock/internal/monitoring"
)

func TestNodeStatusUsesTheLatestAgentRuntimeObservation(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if _, err := e.db.Exec(`UPDATE nodes SET agent_managed = 1, agent_status = 'ONLINE' WHERE id = 'node-1'`); err != nil {
		t.Fatal(err)
	}

	command, err := e.commands.Enqueue(context.Background(), control.EnqueueRequest{
		NodeID: "node-1", Type: agentproto.CommandObserveStatus,
		Payload: agentproto.ObserveStatusPayload{}, Deadline: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.commands.Lease(context.Background(), "node-1", time.Millisecond); err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(agentproto.ObserveStatusResult{
		CoreObserved: true, CoreRunning: true, PID: 4242,
		Version: "26.10.21", VersionVerified: true,
		ActiveConfigSHA256: strings.Repeat("a", 64), ObservedAtMs: 1700000000123,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.commands.RecordResult(context.Background(), "node-1", agentproto.CommandResult{
		CommandID: command.ID, NodeID: "node-1", State: agentproto.StateSucceeded,
		Result: result, ResultSHA256: agentproto.Digest(result),
	}); err != nil {
		t.Fatal(err)
	}

	response := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/status", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Runtime struct {
			Known        bool   `json:"known"`
			CoreRunning  bool   `json:"core_running"`
			PID          int    `json:"pid"`
			Version      string `json:"version"`
			ObservedAtMs int64  `json:"observed_at_ms"`
		} `json:"runtime"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Runtime.Known || !body.Runtime.CoreRunning || body.Runtime.PID != 4242 ||
		body.Runtime.Version != "26.10.21" || body.Runtime.ObservedAtMs != 1700000000123 {
		t.Fatalf("runtime = %+v", body.Runtime)
	}
}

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
	if response := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/inbounds", nil, viewer.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user scoped read = %d, want 403", response.Code)
	}
}

func TestNodeScopedInboundMutationsBindThePathNode(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	body := []byte(`{"node_id":"node-other","tag":"v2-inbound","protocol":"VLESS","listen_address":"0.0.0.0","listen_port":9444,"enabled":true,"tls":{"server_name":"example.com","certificate_ref":"example.com.crt","key_ref":"example.com.key","alpn":["h2"]}}`)
	if response := e.do(t, http.MethodPost, "/api/v2/nodes/node-1/inbounds", body, login.cookie, login.csrf); response.Code != http.StatusBadRequest {
		t.Fatalf("mismatched create = %d, want 400", response.Code)
	}
	body = []byte(`{"tag":"v2-inbound","protocol":"VLESS","listen_address":"0.0.0.0","listen_port":9444,"enabled":true,"tls":{"server_name":"example.com","certificate_ref":"example.com.crt","key_ref":"example.com.key","alpn":["h2"]}}`)
	created := e.do(t, http.MethodPost, "/api/v2/nodes/node-1/inbounds", body, login.cookie, login.csrf)
	if created.Code != http.StatusAccepted {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	var createdBody struct {
		Inbound inboundResponse `json:"inbound"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &createdBody); err != nil {
		t.Fatal(err)
	}
	inbound := createdBody.Inbound
	update := []byte(`{"expected_revision":1,"tag":"v2-updated"}`)
	if response := e.do(t, http.MethodPatch, "/api/v2/nodes/node-other/inbounds/"+inbound.ID, update, login.cookie, login.csrf); response.Code != http.StatusNotFound {
		t.Fatalf("cross-node update = %d, want 404", response.Code)
	}
	if response := e.do(t, http.MethodDelete, "/api/v2/nodes/node-1/inbounds/"+inbound.ID+"?expected_revision=1", nil, login.cookie, login.csrf); response.Code != http.StatusAccepted {
		t.Fatalf("delete = %d %s", response.Code, response.Body.String())
	}
}

func TestNodeScopedInboundCreateStartsStructuralConfigApply(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	body := []byte(`{"tag":"auto-apply","protocol":"TROJAN","listen_address":"0.0.0.0","listen_port":9445,"enabled":true,"tls":{"server_name":"example.com","certificate_ref":"example.com.crt","key_ref":"example.com.key"}}`)
	response := e.do(t, http.MethodPost, "/api/v2/nodes/node-1/inbounds", body, login.cookie, login.csrf)
	if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"operation"`) || !strings.Contains(response.Body.String(), `"inbound"`) {
		t.Fatalf("response=%d %s", response.Code, response.Body.String())
	}
	if e.configApply.request.NodeID != "node-1" || e.configApply.request.Source != "INBOUND" {
		t.Fatalf("request=%+v", e.configApply.request)
	}
	if !strings.Contains(string(e.configApply.request.Editable), `{}`) {
		t.Fatalf("editable=%s", e.configApply.request.Editable)
	}
}
