package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/agentproto"
	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/user"
)

// Remote error classes.
var (
	ErrRemoteNodeUnavailable = errors.New("control: remote node is not Agent managed")
	ErrRemoteDeploymentLive  = errors.New("control: another deployment is in progress")
	ErrRemoteActiveMismatch  = errors.New("control: expected active hash does not match")
	ErrRemoteRevisionInvalid = errors.New("control: revision is not a release of this node")
)

// RemoteConfig wires the Control-side remote operation service.
type RemoteConfig struct {
	DB          *sql.DB
	Nodes       *NodeService
	Commands    *CommandService
	Users       *user.Repository
	Renderer    *xray.Renderer
	Coordinator *coordination.Coordinator
	Dir         string
	Now         func() time.Time
}

// RemoteService renders node-independent templates and drives Agent commands.
type RemoteService struct {
	db       *sql.DB
	nodes    *NodeService
	commands *CommandService
	users    *user.Repository
	renderer *xray.Renderer
	coord    *coordination.Coordinator
	dir      string
	now      func() time.Time
}

// NewRemoteService returns a remote operation service.
func NewRemoteService(cfg RemoteConfig) (*RemoteService, error) {
	if cfg.DB == nil || cfg.Nodes == nil || cfg.Commands == nil || cfg.Users == nil ||
		cfg.Renderer == nil || cfg.Coordinator == nil || cfg.Dir == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "control.NewRemoteService", "remote service dependencies are incomplete")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &RemoteService{db: cfg.DB, nodes: cfg.Nodes, commands: cfg.Commands,
		users: cfg.Users, renderer: cfg.Renderer, coord: cfg.Coordinator, dir: cfg.Dir, now: now}, nil
}

// RenderedNode is the portable template and controlled metadata of one node.
type RenderedNode struct {
	NodeID             string
	Generation         int64
	Template           json.RawMessage
	TemplateSHA256     string
	Inbounds           []agentproto.InboundSpec
	Users              []agentproto.UserSpec
	NodeAdvertisedHost string
}

// RemoteDeployment is the 202 result of a remote release.
type RemoteDeployment struct {
	DeploymentID string
	CommandID    string
	Generation   int64
	State        string
}

// RenderNode builds the complete desired template and user set.
func (r *RemoteService) RenderNode(ctx context.Context, nodeID string) (*RenderedNode, error) {
	const op = "control.RemoteService.RenderNode"
	node, err := r.nodes.Find(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	snapshot, err := r.users.SnapshotDesired(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	snapshot.Config.Portable = true
	rendered, err := r.renderer.Render(snapshot.Config)
	if err != nil {
		return nil, err
	}
	canonical, digest, err := canonicalTemplate(rendered.Content)
	if err != nil {
		return nil, err
	}
	inbounds, err := r.inboundSpecs(ctx, nodeID, node.AdvertisedHost)
	if err != nil {
		return nil, err
	}
	replaces, err := r.replaceRuntimeKeys(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	users := []agentproto.UserSpec{}
	for _, inbound := range snapshot.Config.Inbounds {
		for _, desired := range inbound.Users {
			if !desired.Enabled {
				continue
			}
			users = append(users, agentproto.UserSpec{
				InboundTag: inbound.Tag, RuntimeKey: desired.RuntimeKey,
				Protocol: string(desired.Credential.Protocol), Secret: desired.Credential.Secret,
				Present: true, Replace: replaces[desired.RuntimeKey],
			})
		}
	}
	return &RenderedNode{
		NodeID: nodeID, Generation: snapshot.Generation,
		Template: canonical, TemplateSHA256: digest,
		Inbounds: inbounds, Users: users, NodeAdvertisedHost: node.AdvertisedHost,
	}, nil
}

// canonicalTemplate compacts the rendered JSON so the digest covers exactly
// the bytes embedded in command payloads and revision files. encoding/json
// compacts nested RawMessage values, so hashing the indented renderer output
// would create a digest that the Agent can never reproduce.
func canonicalTemplate(content []byte) (json.RawMessage, string, error) {
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, content); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buffer.Bytes())
	return json.RawMessage(buffer.Bytes()), hex.EncodeToString(sum[:]), nil
}

func (r *RemoteService) inboundSpecs(ctx context.Context, nodeID, advertisedHost string) ([]agentproto.InboundSpec, error) {
	const op = "control.RemoteService.inboundSpecs"
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tag, protocol, enabled, listen_address, listen_port, COALESCE(advertised_port, 0), tls_json
		FROM inbounds WHERE node_id = ? ORDER BY tag ASC`, nodeID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	defer rows.Close()
	var out []agentproto.InboundSpec
	for rows.Next() {
		var (
			spec    agentproto.InboundSpec
			enabled int
			tlsRaw  []byte
		)
		if err := rows.Scan(&spec.InboundID, &spec.Tag, &spec.Protocol, &enabled,
			&spec.ListenAddress, &spec.ListenPort, &spec.AdvertisedPort, &tlsRaw); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan inbound: %v", err)
		}
		spec.Enabled = enabled == 1
		spec.AdvertisedHost = advertisedHost
		var tlsDoc struct {
			ServerName string   `json:"serverName"`
			ALPN       []string `json:"alpn"`
		}
		if err := json.Unmarshal(tlsRaw, &tlsDoc); err == nil {
			spec.ServerName = tlsDoc.ServerName
			spec.ALPN = tlsDoc.ALPN
		}
		out = append(out, spec)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	return out, nil
}

func (r *RemoteService) replaceRuntimeKeys(ctx context.Context, nodeID string) (map[string]bool, error) {
	const op = "control.RemoteService.replaceRuntimeKeys"
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT c.runtime_key FROM runtime_user_operations o
		JOIN user_credentials c ON c.id = o.credential_id
		WHERE o.node_id = ? AND o.operation = 'REPLACE'
		  AND o.state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`, nodeID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read pending replacements: %v", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan replacement: %v", err)
		}
		out[key] = true
	}
	return out, rows.Err()
}

// Deploy renders and queues one APPLY_CONFIG release.
func (r *RemoteService) Deploy(ctx context.Context, nodeID, expectedActiveHash, adminID string) (*RemoteDeployment, error) {
	const op = "control.RemoteService.Deploy"
	node, err := r.nodes.Find(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !node.AgentManaged || node.AgentStatus == "REVOKED" {
		return nil, ErrRemoteNodeUnavailable
	}
	activeID, activeHash, err := r.activeRevision(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if expectedActiveHash != "" && expectedActiveHash != activeHash {
		return nil, ErrRemoteActiveMismatch
	}
	lease, err := r.coord.Acquire(ctx, nodeID, coordination.OwnerDeployment, "remote-deploy-"+ulid.Make().String(), 2*time.Minute)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lease.Release(context.Background()) }()
	rendered, err := r.RenderNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	contentPath, err := r.writeTemplate(nodeID, rendered.Template)
	if err != nil {
		return nil, err
	}
	deploymentID := ulid.Make().String()
	revisionID := ulid.Make().String()
	newGeneration := rendered.Generation + 1
	now := r.now().UnixMilli()
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		var current int64
		if err := tx.QueryRowContext(ctx, `SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&current); err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, current); err != nil {
			return err
		}
		newGeneration = current + 1
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET desired_generation = ?, updated_at_ms = ? WHERE id = ?`,
			newGeneration, now, nodeID); err != nil {
			return err
		}
		var previous any
		if activeID != "" {
			previous = activeID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO config_revisions
				(id, node_id, generation, kind, state, content_path, content_sha256,
				 created_by_admin_id, created_at_ms)
			VALUES (?, ?, ?, 'RELEASE', 'VALIDATED', ?, ?, ?, ?)`,
			revisionID, nodeID, newGeneration, contentPath, rendered.TemplateSHA256,
			nullable(adminID), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO deployments
				(id, node_id, candidate_revision_id, previous_revision_id, expected_active_hash,
				 fencing_token, state, lease_owner, started_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, 'APPLYING', ?, ?)`,
			deploymentID, nodeID, revisionID, previous, expectedActiveHash,
			lease.FencingToken, lease.OwnerID, now); err != nil {
			if isUnique(err) {
				return ErrRemoteDeploymentLive
			}
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrRemoteDeploymentLive) {
			return nil, err
		}
		if core.ClassOf(err) != nil {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "persist deployment: %v", err)
	}
	payload := agentproto.ApplyConfigPayload{
		Generation: newGeneration, ConfigSHA256: rendered.TemplateSHA256,
		Config: rendered.Template, ExpectedActiveSHA256: expectedActiveHash,
		Reason: "release", Inbounds: rendered.Inbounds, NodeAdvertisedHost: rendered.NodeAdvertisedHost,
	}
	command, err := r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: nodeID, Type: agentproto.CommandApplyConfig, Generation: newGeneration,
		Deadline: 5 * time.Minute, Payload: payload,
	})
	if err != nil {
		_ = r.markDeploymentRejected(ctx, deploymentID, "COMMAND_ENQUEUE_FAILED")
		return nil, err
	}
	if err := r.insertContext(ctx, command.ID, "DEPLOY", nodeID, deploymentID, newGeneration,
		rendered.TemplateSHA256, lease.FencingToken); err != nil {
		return nil, err
	}
	return &RemoteDeployment{DeploymentID: deploymentID, CommandID: command.ID,
		Generation: newGeneration, State: string(agentproto.StatePending)}, nil
}

// Rollback queues an APPLY_CONFIG using a selected historical RELEASE.
func (r *RemoteService) Rollback(ctx context.Context, nodeID, revisionID, expectedActiveHash string) (*RemoteDeployment, error) {
	const op = "control.RemoteService.Rollback"
	if _, err := r.nodes.Find(ctx, nodeID); err != nil {
		return nil, err
	}
	var (
		contentPath, templateSHA, kind string
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT content_path, content_sha256, kind FROM config_revisions
		WHERE id = ? AND node_id = ?`, revisionID, nodeID).Scan(&contentPath, &templateSHA, &kind)
	if errors.Is(err, sql.ErrNoRows) || kind != "RELEASE" {
		return nil, ErrRemoteRevisionInvalid
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read revision: %v", err)
	}
	templateBytes, err := os.ReadFile(contentPath)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read revision content: %v", err)
	}
	sum := sha256.Sum256(templateBytes)
	if hex.EncodeToString(sum[:]) != templateSHA {
		return nil, core.NewError(core.ErrUnavailable, op, "the revision file does not match its digest")
	}
	activeID, activeHash, err := r.activeRevision(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if expectedActiveHash != "" && expectedActiveHash != activeHash {
		return nil, ErrRemoteActiveMismatch
	}
	lease, err := r.coord.Acquire(ctx, nodeID, coordination.OwnerDeployment, "remote-rollback-"+ulid.Make().String(), 2*time.Minute)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lease.Release(context.Background()) }()
	node, err := r.nodes.Find(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	inbounds, err := r.inboundSpecs(ctx, nodeID, node.AdvertisedHost)
	if err != nil {
		return nil, err
	}
	deploymentID := ulid.Make().String()
	newGeneration := int64(0)
	now := r.now().UnixMilli()
	err = database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		var current int64
		if err := tx.QueryRowContext(ctx, `SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&current); err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, current); err != nil {
			return err
		}
		newGeneration = current + 1
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET desired_generation = ?, updated_at_ms = ? WHERE id = ?`,
			newGeneration, now, nodeID); err != nil {
			return err
		}
		var previous any
		if activeID != "" {
			previous = activeID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO deployments
				(id, node_id, candidate_revision_id, previous_revision_id, expected_active_hash,
				 fencing_token, state, lease_owner, started_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, 'APPLYING', ?, ?)`,
			deploymentID, nodeID, revisionID, previous, expectedActiveHash,
			lease.FencingToken, lease.OwnerID, now); err != nil {
			if isUnique(err) {
				return ErrRemoteDeploymentLive
			}
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrRemoteDeploymentLive) {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "persist rollback deployment: %v", err)
	}
	payload := agentproto.ApplyConfigPayload{
		Generation: newGeneration, ConfigSHA256: templateSHA, Config: templateBytes,
		ExpectedActiveSHA256: expectedActiveHash, Reason: "rollback", Inbounds: inbounds,
		NodeAdvertisedHost: node.AdvertisedHost,
	}
	command, err := r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: nodeID, Type: agentproto.CommandApplyConfig, Generation: newGeneration,
		Deadline: 5 * time.Minute, Payload: payload,
	})
	if err != nil {
		_ = r.markDeploymentRejected(ctx, deploymentID, "COMMAND_ENQUEUE_FAILED")
		return nil, err
	}
	if err := r.insertContext(ctx, command.ID, "DEPLOY", nodeID, deploymentID, newGeneration,
		templateSHA, lease.FencingToken); err != nil {
		return nil, err
	}
	return &RemoteDeployment{DeploymentID: deploymentID, CommandID: command.ID,
		Generation: newGeneration, State: string(agentproto.StatePending)}, nil
}

// ReconcileNow renders and queues one RECONCILE_USERS command.
func (r *RemoteService) ReconcileNow(ctx context.Context, nodeID string) (*Command, error) {
	rendered, err := r.RenderNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	return r.enqueueReconcile(ctx, rendered)
}

func (r *RemoteService) enqueueReconcile(ctx context.Context, rendered *RenderedNode) (*Command, error) {
	payload := agentproto.ReconcileUsersPayload{
		Generation: rendered.Generation, ConfigSHA256: rendered.TemplateSHA256,
		Config: rendered.Template, Users: rendered.Users, Inbounds: rendered.Inbounds,
		NodeAdvertisedHost: rendered.NodeAdvertisedHost, Observe: true,
	}
	command, err := r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: rendered.NodeID, Type: agentproto.CommandReconcileUsers,
		Generation: rendered.Generation, Deadline: 5 * time.Minute, Payload: payload,
	})
	if err != nil {
		return nil, err
	}
	if err := r.insertContext(ctx, command.ID, "RECONCILE", rendered.NodeID, rendered.NodeID,
		rendered.Generation, rendered.TemplateSHA256, command.FencingToken); err != nil {
		return nil, err
	}
	return command, nil
}

// ApplyEffective queues a validated effective candidate with no automatic rollback.
func (r *RemoteService) ApplyEffective(ctx context.Context, nodeID, operationID string,
	prepared *config.PreparedDocument, expectedActiveSHA256 string) (*Command, error) {
	if prepared == nil || prepared.SHA256 == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "control.RemoteService.ApplyEffective", "prepared configuration is required")
	}
	node, err := r.nodes.Find(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	inbounds, err := r.inboundSpecs(ctx, nodeID, node.AdvertisedHost)
	if err != nil {
		return nil, err
	}
	payload := agentproto.ApplyConfigPayload{
		OperationID: operationID, ProposedPlan: "RESTART", NoRollback: true,
		Generation: prepared.Generation, ConfigSHA256: prepared.SHA256,
		Config: prepared.Effective, ExpectedActiveSHA256: expectedActiveSHA256,
		Reason: "effective-config", Inbounds: inbounds, NodeAdvertisedHost: node.AdvertisedHost,
	}
	command, err := r.commands.Enqueue(ctx, EnqueueRequest{NodeID: nodeID,
		Type: agentproto.CommandApplyConfig, Generation: prepared.Generation,
		Deadline: 5 * time.Minute, Payload: payload})
	if err != nil {
		return nil, err
	}
	if err := r.insertContext(ctx, command.ID, "EFFECTIVE_APPLY", nodeID, operationID,
		prepared.Generation, prepared.SHA256, command.FencingToken); err != nil {
		return nil, err
	}
	return command, nil
}

// Observe queues an OBSERVE_STATUS command.
func (r *RemoteService) Observe(ctx context.Context, nodeID string) (*Command, error) {
	return r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: nodeID, Type: agentproto.CommandObserveStatus,
		Payload: agentproto.ObserveStatusPayload{}, Deadline: time.Minute,
	})
}

// Restart queues a controlled RESTART_CORE command.
func (r *RemoteService) Restart(ctx context.Context, nodeID, reason string) (*Command, error) {
	return r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: nodeID, Type: agentproto.CommandRestartCore,
		Payload: agentproto.RestartCorePayload{Reason: reason}, Deadline: 2 * time.Minute,
	})
}

// Diagnostic queues a fixed RUN_DIAGNOSTIC command.
func (r *RemoteService) Diagnostic(ctx context.Context, nodeID, inboundID, kind string) (*Command, error) {
	return r.commands.Enqueue(ctx, EnqueueRequest{
		NodeID: nodeID, Type: agentproto.CommandRunDiagnostic,
		Payload:  agentproto.RunDiagnosticPayload{Kind: kind, NodeID: nodeID, InboundID: inboundID},
		Deadline: time.Minute,
	})
}

func (r *RemoteService) insertContext(ctx context.Context, commandID, kind, nodeID, resourceID string,
	generation int64, subjectSHA string, fencing int64) error {
	const op = "control.RemoteService.insertContext"
	now := r.now().UnixMilli()
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO command_contexts
			(command_id, kind, node_id, resource_id, generation, subject_sha256, state,
			 fencing_token, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, 'PENDING', ?, ?, ?)`,
		commandID, kind, nodeID, resourceID, generation, subjectSHA, fencing, now, now); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "store command context: %v", err)
	}
	return nil
}

func (r *RemoteService) activeRevision(ctx context.Context, nodeID string) (string, string, error) {
	const op = "control.RemoteService.activeRevision"
	var id, hash sql.NullString
	err := r.db.QueryRowContext(ctx, `
		SELECT r.id, r.content_sha256 FROM nodes n
		LEFT JOIN config_revisions r ON r.id = n.active_revision_id
		WHERE n.id = ?`, nodeID).Scan(&id, &hash)
	if err != nil {
		return "", "", core.NewErrorf(core.ErrUnavailable, op, "read active revision: %v", err)
	}
	return id.String, hash.String, nil
}

func (r *RemoteService) writeTemplate(nodeID string, content []byte) (string, error) {
	dir := filepath.Join(r.dir, nodeID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	name := fmt.Sprintf("%s.%s.json", ulid.Make().String(), hex.EncodeToString(sum[:]))
	path := filepath.Join(dir, name)
	if err := writeRemoteFile(path, content); err != nil {
		return "", err
	}
	return path, nil
}

func writeRemoteFile(path string, content []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func (r *RemoteService) markDeploymentRejected(ctx context.Context, deploymentID, code string) error {
	now := r.now().UnixMilli()
	_, err := r.db.ExecContext(ctx, `
		UPDATE deployments SET state = 'REJECTED', error_code = ?, error_message = ?,
			finished_at_ms = ? WHERE id = ? AND state = 'APPLYING'`,
		code, "the remote command could not be queued", now, deploymentID)
	return err
}

// pendingReconcile reports whether a reconcile command is waiting to run.
func (r *RemoteService) pendingReconcile(ctx context.Context, nodeID string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM command_contexts
		WHERE node_id = ? AND kind = 'RECONCILE' AND state = 'PENDING'`, nodeID).Scan(&count)
	return count > 0, err
}

func (r *RemoteService) pendingDeploy(ctx context.Context, nodeID string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM command_contexts
		WHERE node_id = ? AND kind = 'DEPLOY' AND state = 'PENDING'`, nodeID).Scan(&count)
	return count > 0, err
}

// SyncUsersOnce enqueues a reconcile for Agent nodes with open operations.
func (r *RemoteService) SyncUsersOnce(ctx context.Context) error {
	const op = "control.RemoteService.SyncUsersOnce"
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT o.node_id FROM runtime_user_operations o
		JOIN nodes n ON n.id = o.node_id
		WHERE n.agent_managed = 1 AND n.agent_status != 'REVOKED'
		  AND o.state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read pending user operations: %v", err)
	}
	var nodes []string
	for rows.Next() {
		var nodeID string
		if err := rows.Scan(&nodeID); err != nil {
			rows.Close()
			return core.NewErrorf(core.ErrUnavailable, op, "scan pending node: %v", err)
		}
		nodes = append(nodes, nodeID)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, nodeID := range nodes {
		pending, err := r.pendingReconcile(ctx, nodeID)
		if err != nil {
			return err
		}
		deploying, err := r.pendingDeploy(ctx, nodeID)
		if err != nil {
			return err
		}
		if pending || deploying {
			continue
		}
		rendered, err := r.RenderNode(ctx, nodeID)
		if err != nil {
			return err
		}
		if _, err := r.enqueueReconcile(ctx, rendered); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Result convergence

// ResultWorker converges deployments and user operations from terminal
// command results.
type ResultWorker struct {
	db       *sql.DB
	commands *CommandService
	now      func() time.Time
}

// NewResultWorker returns a result worker.
func NewResultWorker(db *sql.DB, commands *CommandService, now func() time.Time) (*ResultWorker, error) {
	if db == nil || commands == nil {
		return nil, errors.New("control: result worker requires database and commands")
	}
	if now == nil {
		now = time.Now
	}
	return &ResultWorker{db: db, commands: commands, now: now}, nil
}

// RunOnce processes every terminal command with a pending context.
func (w *ResultWorker) RunOnce(ctx context.Context) error {
	const op = "control.ResultWorker.RunOnce"
	rows, err := w.db.QueryContext(ctx, `
		SELECT ctx.command_id, ctx.kind, ctx.node_id, ctx.resource_id, ctx.generation,
		       ctx.subject_sha256, c.state
		FROM command_contexts ctx JOIN agent_commands c ON c.id = ctx.command_id
		WHERE ctx.state = 'PENDING'
		  AND c.state IN ('SUCCEEDED','FAILED','UNKNOWN','SUPERSEDED')
		ORDER BY ctx.created_at_ms ASC LIMIT 50`)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read pending contexts: %v", err)
	}
	type pending struct {
		commandID, kind, nodeID, resourceID, subject string
		generation                                   int64
		commandState                                 agentproto.CommandState
	}
	var items []pending
	for rows.Next() {
		var item pending
		var state string
		if err := rows.Scan(&item.commandID, &item.kind, &item.nodeID, &item.resourceID,
			&item.generation, &item.subject, &state); err != nil {
			rows.Close()
			return err
		}
		item.commandState = agentproto.CommandState(state)
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range items {
		command, err := w.commands.Find(ctx, item.commandID)
		if err != nil {
			continue
		}
		switch item.kind {
		case "DEPLOY":
			w.convergeDeploy(ctx, *command, item.nodeID, item.resourceID, item.generation, item.subject)
		case "RECONCILE":
			w.convergeReconcile(ctx, *command, item.nodeID, item.generation, item.subject)
		case "EFFECTIVE_APPLY":
			w.convergeEffectiveApply(ctx, *command, item.nodeID, item.resourceID, item.subject)
		}
		_, _ = w.db.ExecContext(ctx, `
			UPDATE command_contexts SET state = 'DONE', updated_at_ms = ?
			WHERE command_id = ? AND state = 'PENDING'`, w.now().UnixMilli(), item.commandID)
	}
	return nil
}

func (w *ResultWorker) convergeEffectiveApply(ctx context.Context, command Command, nodeID, operationID, subject string) {
	now := w.now().UnixMilli()
	var result agentproto.ApplyConfigResult
	_ = json.Unmarshal(command.Result, &result)
	activeObserved := !result.RolledBack && result.ObservedActiveSHA256 == subject && result.OperationID == operationID
	succeeded := command.State == agentproto.StateSucceeded && result.Healthy && activeObserved
	state, code, message := "FAILED", command.ErrorCode, "the remote configuration apply failed"
	if succeeded {
		state, code, message = "SUCCEEDED", "", ""
	}
	_ = database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE config_apply_operations SET state=?,error_code=NULLIF(?,''),error_message=?,updated_at_ms=?,finished_at_ms=? WHERE id=? AND node_id=?`, state, code, message, now, now, operationID, nodeID); err != nil {
			return err
		}
		if activeObserved {
			if _, err := tx.ExecContext(ctx, `UPDATE effective_configs SET applied_sha256=?,updated_at_ms=? WHERE node_id=? AND desired_sha256=?`, subject, now, nodeID, subject); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE nodes SET observed_generation=CASE WHEN observed_generation<? THEN ? ELSE observed_generation END,updated_at_ms=? WHERE id=?`, result.Generation, result.Generation, now, nodeID)
			return err
		}
		return nil
	})
}

func (w *ResultWorker) convergeDeploy(ctx context.Context, command Command, nodeID, deploymentID string,
	generation int64, subject string) {
	now := w.now().UnixMilli()
	var result agentproto.ApplyConfigResult
	_ = json.Unmarshal(command.Result, &result)
	deploymentState := "DEGRADED"
	errorCode := command.ErrorCode
	switch {
	case command.State == agentproto.StateSucceeded && result.Healthy &&
		!result.RolledBack && !result.Degraded && result.ObservedActiveSHA256 == subject:
		deploymentState = "ACTIVE"
		errorCode = ""
	case result.RolledBack:
		deploymentState = "ROLLED_BACK"
		if errorCode == "" {
			errorCode = "ROLLED_BACK"
		}
	case command.State == agentproto.StateFailed && !result.Degraded:
		deploymentState = "REJECTED"
		if errorCode == "" {
			errorCode = "REJECTED"
		}
	case command.State == agentproto.StateFailed:
		deploymentState = "DEGRADED"
	}
	_ = database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		var candidate, previous sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT candidate_revision_id, previous_revision_id FROM deployments WHERE id = ?`,
			deploymentID).Scan(&candidate, &previous); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE deployments SET state = ?, finished_at_ms = ?, error_code = ?, error_message = ''
			WHERE id = ? AND state = 'APPLYING'`,
			deploymentState, now, nullable(errorCode), deploymentID); err != nil {
			return err
		}
		if deploymentState == "ACTIVE" && candidate.Valid {
			if previous.Valid && previous.String != candidate.String {
				_, _ = tx.ExecContext(ctx, `UPDATE config_revisions SET state = 'SUPERSEDED'
					WHERE id = ? AND state = 'ACTIVE'`, previous.String)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE config_revisions SET state = 'ACTIVE'
				WHERE id = ?`, candidate.String); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE nodes SET active_revision_id = ?, observed_generation = ?, status = 'ACTIVE',
					updated_at_ms = ? WHERE id = ?`,
				candidate.String, generation, now, nodeID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *ResultWorker) convergeReconcile(ctx context.Context, command Command, nodeID string,
	generation int64, subject string) {
	var result agentproto.ReconcileUsersResult
	_ = json.Unmarshal(command.Result, &result)
	verified := command.State == agentproto.StateSucceeded && result.Verified && result.ConfigSHA256 == subject
	now := w.now().UnixMilli()
	_ = database.WithImmediateTx(ctx, w.db, func(tx *sql.Tx) error {
		if verified {
			if _, err := tx.ExecContext(ctx, `
				UPDATE runtime_user_operations SET state = 'SUCCEEDED', error_code = NULL,
					error_message = '', updated_at_ms = ?
				WHERE node_id = ? AND target_generation <= ?
				  AND state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`,
				now, nodeID, generation); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE user_credentials SET sync_state = 'IN_SYNC',
					observed_present = desired_present, reconciled_at_ms = ?, updated_at_ms = ?
				WHERE generation <= ? AND inbound_id IN (
					SELECT id FROM inbounds WHERE node_id = ?)`,
				now, now, generation, nodeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE users SET status = 'REVOKED', updated_at_ms = ?
				WHERE status = 'REVOKING' AND id NOT IN (
					SELECT user_id FROM user_credentials WHERE desired_present = 1)`, now); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE nodes SET observed_generation = CASE WHEN observed_generation < ? THEN ? ELSE observed_generation END,
					updated_at_ms = ? WHERE id = ?`, generation, generation, now, nodeID); err != nil {
				return err
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE runtime_user_operations SET state = 'RETRYABLE', attempts = attempts + 1,
				next_attempt_at_ms = ?, error_code = 'REMOTE_RECONCILE_FAILED',
				error_message = 'the Agent did not verify the desired users', updated_at_ms = ?
			WHERE node_id = ? AND target_generation <= ?
			  AND state IN ('PENDING','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`,
			now+2000, now, nodeID, generation); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE user_credentials SET sync_state = 'DRIFTED', updated_at_ms = ?
			WHERE generation <= ? AND inbound_id IN (
				SELECT id FROM inbounds WHERE node_id = ?)`, now, generation, nodeID)
		return err
	})
}
