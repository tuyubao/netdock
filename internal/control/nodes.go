package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	nodepkg "netdock/internal/nodes"
)

// NodeService owns node CRUD and Agent heartbeat metadata.
type NodeService struct {
	db  *sql.DB
	now func() time.Time
}

// NewNodeService returns a node service.
func NewNodeService(db *sql.DB, now func() time.Time) (*NodeService, error) {
	if db == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "control.NewNodeService", "database is required")
	}
	if now == nil {
		now = time.Now
	}
	return &NodeService{db: db, now: now}, nil
}

const nodeColumns = `
	SELECT id, name, core_type, COALESCE(advertised_host,''), desired_generation,
	       observed_generation, status, agent_managed, agent_status, agent_version,
	       agent_capabilities_json, last_seen_at_ms, created_at_ms, updated_at_ms
	FROM nodes`

// Create inserts a node. Identity is generated once and preserved by
// in-place upgrades.
func (s *NodeService) Create(ctx context.Context, name, advertisedHost string) (*Node, error) {
	const op = "control.NodeService.Create"
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "\x00\r\n") {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node name is invalid")
	}
	host, err := nodepkg.NormalizeAdvertisedHost(advertisedHost)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	var hostValue any
	if host != "" {
		hostValue = host
	}
	now := s.now().UnixMilli()
	node := &Node{ID: ulid.Make().String(), Name: name, CoreType: "xray",
		AdvertisedHost: host, Status: "ACTIVE", AgentManaged: false,
		AgentStatus: "UNKNOWN", CapabilitiesJSON: "{}", CreatedAtMs: now, UpdatedAtMs: now}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO nodes
			(id, name, core_type, core_version_required, grpc_endpoint,
			 advertised_host, status, agent_managed, agent_status, agent_capabilities_json,
			 created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '26.10.21', '127.0.0.1:10085', ?, 'ACTIVE', 0, 'UNKNOWN', '{}', ?, ?)`,
		node.ID, node.Name, hostValue, now, now)
	if err != nil {
		if isUnique(err) {
			return nil, ErrNodeExists
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "insert node: %v", err)
	}
	return node, nil
}

// NodeUpdate patches mutable node metadata. Identity and generation are not
// changed.
type NodeUpdate struct {
	Name                *string
	AdvertisedHost      *string
	ClearAdvertisedHost bool
}

// Update patches a node.
func (s *NodeService) Update(ctx context.Context, nodeID string, update NodeUpdate) (*Node, error) {
	const op = "control.NodeService.Update"
	if update.Name == nil && update.AdvertisedHost == nil && !update.ClearAdvertisedHost {
		return nil, core.NewError(core.ErrInvalidArgument, op, "at least one field must be provided")
	}
	var name any
	if update.Name != nil {
		value := strings.TrimSpace(*update.Name)
		if value == "" || len(value) > 100 || strings.ContainsAny(value, "\x00\r\n") {
			return nil, core.NewError(core.ErrInvalidArgument, op, "node name is invalid")
		}
		name = value
	}
	var host any
	if update.AdvertisedHost != nil {
		value, err := nodepkg.NormalizeAdvertisedHost(*update.AdvertisedHost)
		if err != nil {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
		}
		if value != "" {
			host = value
		}
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE nodes SET
			name = CASE WHEN ? THEN ? ELSE name END,
			advertised_host = CASE WHEN ? THEN NULL WHEN ? THEN ? ELSE advertised_host END,
			updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
		WHERE id = ?`,
		update.Name != nil, name,
		update.ClearAdvertisedHost, update.AdvertisedHost != nil, host,
		nodeID)
	if err != nil {
		if isUnique(err) {
			return nil, ErrNodeExists
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "update node: %v", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return nil, ErrNodeNotFound
	}
	return s.Find(ctx, nodeID)
}

// Delete removes a node when it owns no inbounds/revisions. Agent state and
// certificates cascade.
func (s *NodeService) Delete(ctx context.Context, nodeID string) error {
	const op = "control.NodeService.Delete"
	result, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, nodeID)
	if err != nil {
		if isForeignKey(err) {
			return ErrNodeInUse
		}
		return core.NewErrorf(core.ErrUnavailable, op, "delete node: %v", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrNodeNotFound
	}
	return nil
}

// Find returns one node.
func (s *NodeService) Find(ctx context.Context, nodeID string) (*Node, error) {
	const op = "control.NodeService.Find"
	node, err := scanNode(s.db.QueryRowContext(ctx, nodeColumns+` WHERE id = ?`, nodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read node: %v", err)
	}
	return node, nil
}

// List returns every node.
func (s *NodeService) List(ctx context.Context) ([]Node, error) {
	const op = "control.NodeService.List"
	rows, err := s.db.QueryContext(ctx, nodeColumns+` ORDER BY name ASC`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read nodes: %v", err)
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan node: %v", err)
		}
		out = append(out, *node)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read nodes: %v", err)
	}
	return out, nil
}

// RecordHeartbeat updates the online status and capabilities after an
// authenticated poll.
func (s *NodeService) RecordHeartbeat(ctx context.Context, nodeID, version string, capabilities any, host ...*agentproto.HostSnapshot) error {
	const op = "control.NodeService.RecordHeartbeat"
	encoded, err := json.Marshal(capabilities)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, op, "encode capabilities: %v", err)
	}
	if len(encoded) > 8192 {
		encoded = []byte(`{}`)
	}
	now := s.now().UnixMilli()
	result, err := s.db.ExecContext(ctx, `
		UPDATE nodes SET agent_status = CASE WHEN agent_status = 'REVOKED' THEN 'REVOKED' ELSE 'ONLINE' END,
			last_seen_at_ms = ?, agent_version = ?, agent_capabilities_json = ?,
			updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
		WHERE id = ? AND agent_managed = 1`, now, version, string(encoded), nodeID)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "record heartbeat: %v", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrAgentUnauthorized
	}
	if len(host) > 0 && host[0] != nil {
		telemetry, marshalErr := json.Marshal(host[0])
		if marshalErr != nil {
			return core.NewErrorf(core.ErrInternal, op, "encode host telemetry: %v", marshalErr)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_state (node_id,host_telemetry_json) VALUES (?,?) ON CONFLICT(node_id) DO UPDATE SET host_telemetry_json=excluded.host_telemetry_json`, nodeID, string(telemetry)); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "record host telemetry: %v", err)
		}
	}
	return nil
}

// Telemetry returns the latest optional Agent host observation.
func (s *NodeService) Telemetry(ctx context.Context, nodeID string) (*agentproto.HostSnapshot, error) {
	var raw sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT host_telemetry_json FROM agent_state WHERE node_id=?`, nodeID).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	var out agentproto.HostSnapshot
	if err := json.Unmarshal([]byte(raw.String), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListTelemetry skips malformed snapshots so one agent cannot hide other nodes' data.
func (s *NodeService) ListTelemetry(ctx context.Context) (map[string]*agentproto.HostSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT node_id,host_telemetry_json FROM agent_state WHERE host_telemetry_json IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]*agentproto.HostSnapshot)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var host agentproto.HostSnapshot
		if json.Unmarshal(raw, &host) == nil {
			result[id] = &host
		}
	}
	return result, rows.Err()
}

// MarkOffline transitions online nodes without a recent heartbeat.
func (s *NodeService) MarkOffline(ctx context.Context, threshold time.Duration) (int64, error) {
	const op = "control.NodeService.MarkOffline"
	cutoff := s.now().Add(-threshold).UnixMilli()
	result, err := s.db.ExecContext(ctx, `
		UPDATE nodes SET agent_status = 'OFFLINE',
			updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
		WHERE agent_managed = 1 AND agent_status = 'ONLINE'
		  AND (last_seen_at_ms IS NULL OR last_seen_at_ms < ?)`, cutoff)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "mark nodes offline: %v", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var (
		node     Node
		managed  int
		lastSeen sql.NullInt64
	)
	if err := row.Scan(&node.ID, &node.Name, &node.CoreType, &node.AdvertisedHost,
		&node.DesiredGeneration, &node.ObservedGeneration, &node.Status, &managed,
		&node.AgentStatus, &node.AgentVersion, &node.CapabilitiesJSON, &lastSeen,
		&node.CreatedAtMs, &node.UpdatedAtMs); err != nil {
		return nil, err
	}
	node.AgentManaged = managed == 1
	if lastSeen.Valid {
		node.LastSeenAtMs = &lastSeen.Int64
	}
	return &node, nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

func isForeignKey(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "foreign key constraint")
}
