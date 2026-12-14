package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestOverviewRejectsInvalidRange(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	response := e.do(t, http.MethodGet, "/api/v2/overview?since_ms=2000&until_ms=1000", nil, login.cookie, "")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestOverviewReturnsGlobalNodeAndUserSummaries(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	response := e.do(t, http.MethodGet, "/api/v2/overview?since_ms=0&until_ms=60000", nil, login.cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		Summary struct {
			NodesTotal   int   `json:"nodes_total"`
			Inbounds     int   `json:"inbounds"`
			ActiveUsers  int   `json:"active_users"`
			TrafficBytes int64 `json:"traffic_bytes"`
		} `json:"summary"`
		Nodes []struct {
			ID           string   `json:"id"`
			InboundCount int      `json:"inbound_count"`
			Protocols    []string `json:"protocols"`
		} `json:"nodes"`
		Users []struct {
			ID        string   `json:"id"`
			NodeCount int      `json:"node_count"`
			Protocols []string `json:"protocols"`
		} `json:"users"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Summary.NodesTotal != 1 || result.Summary.Inbounds != 1 || result.Summary.ActiveUsers != 1 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if len(result.Nodes) != 1 || result.Nodes[0].InboundCount != 1 || len(result.Nodes[0].Protocols) != 1 {
		t.Fatalf("nodes=%+v", result.Nodes)
	}
	if len(result.Users) != 1 || result.Users[0].NodeCount != 1 || len(result.Users[0].Protocols) != 1 {
		t.Fatalf("users=%+v", result.Users)
	}
}

func TestOverviewDisabledInboundStillCountsForUser(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	if _, err := e.db.Exec("UPDATE inbounds SET enabled=0"); err != nil {
		t.Fatal(err)
	}
	response := e.do(t, http.MethodGet, "/api/v2/overview?since_ms=0&until_ms=60000", nil, login.cookie, "")
	var result struct {
		Summary struct {
			Inbounds int `json:"inbounds"`
		} `json:"summary"`
		Users []struct {
			NodeCount int `json:"node_count"`
		} `json:"users"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Summary.Inbounds != 0 || len(result.Users) != 1 || result.Users[0].NodeCount != 1 {
		t.Fatalf("unexpected disabled inbound counts: %+v", result)
	}
}
