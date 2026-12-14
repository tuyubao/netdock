package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/agentproto"
	"netdock/internal/operations"
	"netdock/internal/traffic"
)

type overviewSummary struct {
	NodesOnline  int   `json:"nodes_online"`
	NodesTotal   int   `json:"nodes_total"`
	ActiveUsers  int   `json:"active_users"`
	Inbounds     int   `json:"inbounds"`
	TrafficBytes int64 `json:"traffic_bytes"`
}

type overviewNode struct {
	ID               string                   `json:"id"`
	Name             string                   `json:"name"`
	AdvertisedHost   string                   `json:"advertised_host,omitempty"`
	Online           bool                     `json:"online"`
	AgentStatus      string                   `json:"agent_status"`
	InboundCount     int                      `json:"inbound_count"`
	Protocols        []string                 `json:"protocols"`
	BandwidthUpBps   uint64                   `json:"bandwidth_up_bps"`
	BandwidthDownBps uint64                   `json:"bandwidth_down_bps"`
	Host             *agentproto.HostSnapshot `json:"host,omitempty"`
}

type overviewUser struct {
	ID                string   `json:"id"`
	DisplayName       string   `json:"display_name"`
	Status            string   `json:"status"`
	ExpiresAtMs       *int64   `json:"expires_at_ms,omitempty"`
	TrafficLimitBytes *int64   `json:"traffic_limit_bytes,omitempty"`
	UsedBytes         int64    `json:"used_bytes"`
	BandwidthUpBps    uint64   `json:"bandwidth_up_bps"`
	BandwidthDownBps  uint64   `json:"bandwidth_down_bps"`
	NodeCount         int      `json:"node_count"`
	Protocols         []string `json:"protocols"`
}

type overviewResponse struct {
	SinceMs    int64                `json:"since_ms"`
	UntilMs    int64                `json:"until_ms"`
	Summary    overviewSummary      `json:"summary"`
	Management operations.HostState `json:"management"`
	Nodes      []overviewNode       `json:"nodes"`
	Users      []overviewUser       `json:"users"`
}

func overviewRange(c *gin.Context) (int64, int64, bool) {
	until := time.Now().UnixMilli()
	since := until - 24*time.Hour.Milliseconds()
	var err error
	if raw := strings.TrimSpace(c.Query("until_ms")); raw != "" {
		until, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, 0, false
		}
	}
	if raw := strings.TrimSpace(c.Query("since_ms")); raw != "" {
		since, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, 0, false
		}
	}
	if since < 0 || until <= since || until-since > traffic.MaxReportSpanMs {
		return 0, 0, false
	}
	return since, until, true
}

func (s *server) overview(c *gin.Context) {
	since, until, ok := overviewRange(c)
	if !ok {
		writeError(c, http.StatusBadRequest, "INVALID_RANGE", "the overview time range is invalid")
		return
	}
	ctx := c.Request.Context()
	response := overviewResponse{SinceMs: since, UntilMs: until, Nodes: []overviewNode{}, Users: []overviewUser{}}
	// Sample only the host metrics shown here. Overlap the sampling interval
	// with SQL work, and allow the sampler to exit if a query fails early.
	host := make(chan operations.HostState, 1)
	go func() { host <- operations.ObserveHost(ctx) }()
	nodes, err := s.cfg.ControlNodes.List(ctx)
	if err != nil {
		mapError(c, err)
		return
	}
	inboundByNode := map[string]int{}
	protocolsByNode := map[string]map[string]bool{}
	nodeByInbound := map[string]string{}
	rows, err := s.cfg.DB.QueryContext(ctx, `SELECT id,node_id,UPPER(protocol),enabled FROM inbounds`)
	if err != nil {
		mapError(c, err)
		return
	}
	for rows.Next() {
		var id, nodeID, protocol string
		var enabled int
		if err := rows.Scan(&id, &nodeID, &protocol, &enabled); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		// User node counts include disabled inbounds. Infrastructure totals only include enabled ones.
		nodeByInbound[id] = nodeID
		if enabled != 1 {
			continue
		}
		response.Summary.Inbounds++
		inboundByNode[nodeID]++
		if protocolsByNode[nodeID] == nil {
			protocolsByNode[nodeID] = map[string]bool{}
		}
		protocolsByNode[nodeID][protocol] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		mapError(c, err)
		return
	}
	currentSince := until - 60000
	nodeRates := map[string][2]uint64{}
	rows, err = s.cfg.DB.QueryContext(ctx, `SELECT node_id, COALESCE(SUM(CASE WHEN direction='UPLINK' THEN delta_bytes ELSE 0 END),0), COALESCE(SUM(CASE WHEN direction='DOWNLINK' THEN delta_bytes ELSE 0 END),0) FROM usage_ledger WHERE observed_at_ms>=? AND observed_at_ms<? GROUP BY node_id`, currentSince, until)
	if err != nil {
		mapError(c, err)
		return
	}
	for rows.Next() {
		var id string
		var up, down uint64
		if err := rows.Scan(&id, &up, &down); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		nodeRates[id] = [2]uint64{up / 60, down / 60}
	}
	rows.Close()
	// Telemetry is optional. Keep the overview available if sampling fails.
	hosts, _ := s.cfg.ControlNodes.ListTelemetry(ctx)
	for _, node := range nodes {
		protocols := keys(protocolsByNode[node.ID])
		rate := nodeRates[node.ID]
		telemetry := hosts[node.ID]
		if telemetry != nil && time.Now().UnixMilli()-telemetry.ObservedAtMs > 90000 {
			telemetry = nil
		}
		online := node.AgentManaged && node.AgentStatus == "ONLINE"
		if !node.AgentManaged {
			online = node.Status == "ACTIVE"
		}
		response.Nodes = append(response.Nodes, overviewNode{ID: node.ID, Name: node.Name, AdvertisedHost: node.AdvertisedHost, Online: online, AgentStatus: node.AgentStatus, InboundCount: inboundByNode[node.ID], Protocols: protocols, BandwidthUpBps: rate[0], BandwidthDownBps: rate[1], Host: telemetry})
		response.Summary.NodesTotal++
		if online {
			response.Summary.NodesOnline++
		}
	}
	users, err := s.cfg.UserQuery.ListUsers(ctx, "")
	if err != nil {
		mapError(c, err)
		return
	}
	userUsage := map[string][4]int64{}
	usageSince := min(since, currentSince)
	rows, err = s.cfg.DB.QueryContext(ctx, `SELECT user_id, COALESCE(SUM(CASE WHEN observed_at_ms>=? AND direction='UPLINK' THEN delta_bytes ELSE 0 END),0), COALESCE(SUM(CASE WHEN observed_at_ms>=? AND direction='DOWNLINK' THEN delta_bytes ELSE 0 END),0), COALESCE(SUM(CASE WHEN observed_at_ms>=? THEN delta_bytes ELSE 0 END),0) FROM usage_ledger WHERE observed_at_ms>=? AND observed_at_ms<? GROUP BY user_id`, currentSince, currentSince, since, usageSince, until)
	if err != nil {
		mapError(c, err)
		return
	}
	for rows.Next() {
		var id string
		var up, down, ranged int64
		if err := rows.Scan(&id, &up, &down, &ranged); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		userUsage[id] = [4]int64{up, down, ranged, 0}
	}
	rows.Close()
	rows, err = s.cfg.DB.QueryContext(ctx, `SELECT user_id,total_bytes FROM usage_user_totals`)
	if err != nil {
		mapError(c, err)
		return
	}
	for rows.Next() {
		var id string
		var total int64
		if err := rows.Scan(&id, &total); err != nil {
			rows.Close()
			mapError(c, err)
			return
		}
		usage := userUsage[id]
		usage[3] = total
		userUsage[id] = usage
	}
	rows.Close()
	for _, u := range users {
		// Account-only OWNER/ADMIN rows are not proxy users and must not inflate
		// the customer totals. They appear only after receiving a credential.
		if len(u.Credentials) == 0 {
			continue
		}
		nodeset := map[string]bool{}
		protos := map[string]bool{}
		for _, cred := range u.Credentials {
			protos[strings.ToUpper(string(cred.Protocol))] = true
			if nodeID, ok := nodeByInbound[cred.InboundID]; ok {
				nodeset[nodeID] = true
			}
		}
		usage := userUsage[u.ID]
		response.Users = append(response.Users, overviewUser{ID: u.ID, DisplayName: u.DisplayName, Status: u.Status, ExpiresAtMs: u.ExpiresAtMs, TrafficLimitBytes: u.TrafficLimitBytes, UsedBytes: usage[3], BandwidthUpBps: uint64(usage[0] / 60), BandwidthDownBps: uint64(usage[1] / 60), NodeCount: len(nodeset), Protocols: keys(protos)})
		if u.Status == "ACTIVE" {
			response.Summary.ActiveUsers++
		}
		response.Summary.TrafficBytes += usage[2]
	}
	response.Management = <-host
	c.JSON(http.StatusOK, response)
}

func keys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
