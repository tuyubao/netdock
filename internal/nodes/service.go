// Package nodes owns node metadata that is public to subscriptions and
// diagnostics. It never owns graph state, runtime writes, or enrollment; those
// live in the inbound/user/deployment and Phase 4 control packages.
package nodes

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"regexp"
	"strings"

	"netdock/internal/core"
)

// Node is the public metadata of one node.
type Node struct {
	// ID is the node identifier.
	ID string
	// Name is the unique display name.
	Name string
	// CoreType is the managed core kind.
	CoreType string
	// AdvertisedHost is the operator-published public host. It is empty when
	// no public endpoint has been published.
	AdvertisedHost string
	// DesiredGeneration and ObservedGeneration are the node counters.
	DesiredGeneration, ObservedGeneration int64
	// Status is the node status.
	Status string
	// CreatedAtMs and UpdatedAtMs are database-clock timestamps.
	CreatedAtMs, UpdatedAtMs int64
}

// Error classes.
var (
	// ErrNodeNotFound marks a missing node.
	ErrNodeNotFound = errors.New("nodes: node does not exist")
	// ErrInvalidHost marks a host value that is not a publishable DNS name or
	// IP literal.
	ErrInvalidHost = errors.New("nodes: advertised host is invalid")
)

// Repository persists node metadata.
type Repository struct {
	db *sql.DB
}

// NewRepository returns a node repository.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// List returns every node.
func (r *Repository) List(ctx context.Context) ([]Node, error) {
	const op = "nodes.Repository.List"
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, core_type, COALESCE(advertised_host, ''), desired_generation,
		       observed_generation, status, created_at_ms, updated_at_ms
		FROM nodes ORDER BY name ASC`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read nodes: %v", err)
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.Name, &node.CoreType, &node.AdvertisedHost,
			&node.DesiredGeneration, &node.ObservedGeneration, &node.Status,
			&node.CreatedAtMs, &node.UpdatedAtMs); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan node: %v", err)
		}
		out = append(out, node)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read nodes: %v", err)
	}
	return out, nil
}

// Find returns one node.
func (r *Repository) Find(ctx context.Context, id string) (*Node, error) {
	const op = "nodes.Repository.Find"
	var node Node
	var advertised sql.NullString
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, core_type, advertised_host, desired_generation,
		       observed_generation, status, created_at_ms, updated_at_ms
		FROM nodes WHERE id = ?`, id).Scan(&node.ID, &node.Name, &node.CoreType, &advertised,
		&node.DesiredGeneration, &node.ObservedGeneration, &node.Status,
		&node.CreatedAtMs, &node.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read node: %v", err)
	}
	node.AdvertisedHost = advertised.String
	return &node, nil
}

// SetAdvertisedHost publishes or clears the public host of a node. It does not
// change the Xray configuration generation: the value is public metadata that
// is consumed by subscriptions and public diagnostics.
func (r *Repository) SetAdvertisedHost(ctx context.Context, id, host string) (*Node, error) {
	const op = "nodes.Repository.SetAdvertisedHost"
	normalized, err := NormalizeAdvertisedHost(host)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	var value any
	if normalized != "" {
		value = normalized
	}
	result, err := r.db.ExecContext(ctx, `
		UPDATE nodes SET advertised_host = ?, updated_at_ms = CAST(unixepoch('subsec')*1000 AS INTEGER)
		WHERE id = ?`, value, id)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "update advertised host: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "count updated node: %v", err)
	}
	if affected == 0 {
		return nil, ErrNodeNotFound
	}
	return r.Find(ctx, id)
}

var hostLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeAdvertisedHost validates an operator-published host. It accepts an
// IP literal or a DNS name and rejects the values that are never a meaningful
// public endpoint. It never derives a value from a listener.
func NormalizeAdvertisedHost(host string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", nil
	}
	if strings.ContainsAny(host, " \t\r\n\x00/") || strings.Contains(host, "://") {
		return "", ErrInvalidHost
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			return "", ErrInvalidHost
		}
		return ip.String(), nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) == 0 || len(host) > 253 || host == "localhost" {
		return "", ErrInvalidHost
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if !hostLabelPattern.MatchString(label) {
			return "", ErrInvalidHost
		}
	}
	// A single label is only meaningful as a host name if it is not a
	// reserved local name. Multi-label names are accepted as public names.
	if len(labels) == 1 {
		return "", ErrInvalidHost
	}
	return host, nil
}
