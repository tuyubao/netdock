package inbound

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"netdock/internal/core"
)

// dbNow is the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`

const inboundColumns = `
	SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port,
	       advertised_port, tls_json, revision, created_at_ms, updated_at_ms
	FROM inbounds`

// Repository persists inbound rows. It performs no business validation: the
// service owns the state machine and the lease.
type Repository struct {
	db *sql.DB
}

// NewRepository returns a repository.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// List returns the inbounds of a node, or of every node when nodeID is empty.
func (r *Repository) List(ctx context.Context, nodeID string) ([]Inbound, error) {
	const op = "inbound.Repository.List"
	query := inboundColumns
	args := []any{}
	if strings.TrimSpace(nodeID) != "" {
		query += ` WHERE node_id = ?`
		args = append(args, nodeID)
	}
	query += ` ORDER BY node_id ASC, tag ASC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	defer rows.Close()
	var inbounds []Inbound
	for rows.Next() {
		inbound, err := scanInbound(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan inbound: %v", err)
		}
		inbounds = append(inbounds, *inbound)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	return inbounds, nil
}

// Find returns one inbound.
func (r *Repository) Find(ctx context.Context, id string) (*Inbound, error) {
	const op = "inbound.Repository.Find"
	row := r.db.QueryRowContext(ctx, inboundColumns+` WHERE id = ?`, id)
	inbound, err := scanInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, op, "inbound %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbound: %v", err)
	}
	return inbound, nil
}

func findInboundTx(ctx context.Context, tx *sql.Tx, id string) (*Inbound, error) {
	row := tx.QueryRowContext(ctx, inboundColumns+` WHERE id = ?`, id)
	inbound, err := scanInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "inbound.find", "inbound %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "inbound.find", "read inbound: %v", err)
	}
	return inbound, nil
}

func scanInbound(row interface{ Scan(...any) error }) (*Inbound, error) {
	var (
		inbound        Inbound
		protocol       string
		enabled        int
		advertisedPort sql.NullInt64
		tlsJSON        []byte
	)
	if err := row.Scan(&inbound.ID, &inbound.NodeID, &inbound.Tag, &protocol, &enabled,
		&inbound.ListenAddress, &inbound.Port, &advertisedPort, &tlsJSON, &inbound.Revision,
		&inbound.CreatedAtMs, &inbound.UpdatedAtMs); err != nil {
		return nil, err
	}
	if advertisedPort.Valid {
		port := uint32(advertisedPort.Int64)
		inbound.AdvertisedPort = &port
	}
	inbound.Protocol = protocolFromDB(protocol)
	inbound.Enabled = enabled == 1
	inbound.TLS = decodeTLSJSON(tlsJSON)
	inbound.rawTLS = append([]byte(nil), tlsJSON...)
	return &inbound, nil
}

// Generation returns the node desired generation.
func (r *Repository) Generation(ctx context.Context, nodeID string) (int64, error) {
	const op = "inbound.Repository.Generation"
	var generation int64
	err := r.db.QueryRowContext(ctx, `SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewErrorf(core.ErrNotFound, op, "node %q does not exist", nodeID)
	}
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, op, "read desired generation: %v", err)
	}
	return generation, nil
}

// generationTx reads the node generation inside a transaction.
func generationTx(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewErrorf(core.ErrNotFound, "inbound.generation", "node %q does not exist", nodeID)
	}
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "inbound.generation", "read desired generation: %v", err)
	}
	return generation, nil
}

// bumpGenerationTx increments the node desired generation exactly once.
func bumpGenerationTx(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `
		UPDATE nodes SET desired_generation = desired_generation + 1,
		                 updated_at_ms = `+dbNow+`
		WHERE id = ?`, nodeID); err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "inbound.bumpGeneration", "bump desired generation: %v", err)
	}
	return generationTx(ctx, tx, nodeID)
}

// nodeExists reports whether a node exists.
func (r *Repository) nodeExists(ctx context.Context, nodeID string) (bool, error) {
	var count int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE id = ?`, nodeID).Scan(&count); err != nil {
		return false, core.NewErrorf(core.ErrUnavailable, "inbound.Repository.nodeExists", "read node: %v", err)
	}
	return count == 1, nil
}

// SingleNodeID returns the only node id of a single-node deployment. It is
// empty when zero or multiple nodes exist; multi-node is out of Phase 1.
func (r *Repository) SingleNodeID(ctx context.Context) (string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM nodes ORDER BY id ASC LIMIT 2`)
	if err != nil {
		return "", core.NewErrorf(core.ErrUnavailable, "inbound.Repository.SingleNodeID", "read nodes: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", core.NewErrorf(core.ErrUnavailable, "inbound.Repository.SingleNodeID", "scan node: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", core.NewErrorf(core.ErrUnavailable, "inbound.Repository.SingleNodeID", "read nodes: %v", err)
	}
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		return "", core.NewError(core.ErrNotFound, "inbound.Repository.SingleNodeID", "no node is provisioned")
	default:
		return "", core.NewError(core.ErrInvalidArgument, "inbound.Repository.SingleNodeID",
			"node_id is required when more than one node exists")
	}
}

// ensureUniqueTx rejects a duplicate tag or listener inside the transaction.
func ensureUniqueTx(ctx context.Context, tx *sql.Tx, nodeID, excludeID, tag, address string, port uint32) error {
	var count int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inbounds
		WHERE node_id = ? AND id <> ? AND (tag = ? OR (listen_address = ? AND listen_port = ?))`,
		nodeID, excludeID, tag, address, port).Scan(&count)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "inbound.ensureUnique", "check inbound uniqueness: %v", err)
	}
	if count > 0 {
		return core.NewError(core.ErrAlreadyExists, "inbound.ensureUnique",
			"an inbound with the same tag or listener already exists on the node")
	}
	return nil
}

// insertTx inserts a new inbound.
func insertTx(ctx context.Context, tx *sql.Tx, inbound *Inbound, tlsJSON []byte) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO inbounds
			(id, node_id, tag, protocol, enabled, listen_address, listen_port,
			 advertised_port, transport_json, tls_json, revision, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, `+dbNow+`, `+dbNow+`)`,
		inbound.ID, inbound.NodeID, inbound.Tag, protocolToDB(inbound.Protocol),
		boolToInt(inbound.Enabled), inbound.ListenAddress, inbound.Port,
		nullablePort(inbound.AdvertisedPort),
		string(transportJSONPhase1), string(tlsJSON))
	if err != nil {
		if isUniqueViolation(err) {
			return core.NewError(core.ErrAlreadyExists, "inbound.insert",
				"an inbound with the same tag or listener already exists on the node")
		}
		return core.NewErrorf(core.ErrUnavailable, "inbound.insert", "insert inbound: %v", err)
	}
	inbound.Revision = 1
	return tx.QueryRowContext(ctx,
		`SELECT created_at_ms, updated_at_ms FROM inbounds WHERE id = ?`, inbound.ID).Scan(
		&inbound.CreatedAtMs, &inbound.UpdatedAtMs)
}

// updateTx updates the mutable fields of an inbound with an optimistic
// revision check, returning ErrRevisionConflict when the row moved.
func updateTx(ctx context.Context, tx *sql.Tx, inbound *Inbound, expectedRevision int64, tlsJSON []byte) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE inbounds
		SET tag = ?, enabled = ?, listen_address = ?, listen_port = ?,
		    advertised_port = ?, tls_json = ?, revision = revision + 1,
		    updated_at_ms = `+dbNow+`
		WHERE id = ? AND revision = ?`,
		inbound.Tag, boolToInt(inbound.Enabled), inbound.ListenAddress, inbound.Port,
		nullablePort(inbound.AdvertisedPort), string(tlsJSON), inbound.ID, expectedRevision)
	if err != nil {
		if isUniqueViolation(err) {
			return core.NewError(core.ErrAlreadyExists, "inbound.update",
				"an inbound with the same tag or listener already exists on the node")
		}
		return core.NewErrorf(core.ErrUnavailable, "inbound.update", "update inbound: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "inbound.update", "count update: %v", err)
	}
	if affected != 1 {
		return ErrRevisionConflict
	}
	inbound.Revision = expectedRevision + 1
	return tx.QueryRowContext(ctx,
		`SELECT updated_at_ms FROM inbounds WHERE id = ?`, inbound.ID).Scan(&inbound.UpdatedAtMs)
}

// countCredentialsTx returns the credentials that reference an inbound.
func countCredentialsTx(ctx context.Context, tx *sql.Tx, inboundID string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM user_credentials WHERE inbound_id = ?`, inboundID).Scan(&count)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "inbound.countCredentials", "read credentials: %v", err)
	}
	return count, nil
}

// deleteTx deletes an inbound with an optimistic revision check.
func deleteTx(ctx context.Context, tx *sql.Tx, id string, expectedRevision int64) error {
	result, err := tx.ExecContext(ctx,
		`DELETE FROM inbounds WHERE id = ? AND revision = ?`, id, expectedRevision)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "inbound.delete", "delete inbound: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "inbound.delete", "count delete: %v", err)
	}
	if affected != 1 {
		return ErrRevisionConflict
	}
	return nil
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func protocolFromDB(value string) core.Protocol {
	switch strings.ToLower(value) {
	case "trojan":
		return core.ProtocolTrojan
	case "vless":
		return core.ProtocolVLESS
	default:
		return core.ProtocolUnknown
	}
}

func protocolToDB(protocol core.Protocol) string { return strings.ToLower(string(protocol)) }

// nullablePort renders an optional public port for SQLite.
func nullablePort(port *uint32) any {
	if port == nil {
		return nil
	}
	return *port
}
