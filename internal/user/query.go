package user

import (
	"context"
	"database/sql"
	"errors"

	"netdock/internal/core"
)

// CredentialView is the redacted credential state exposed by the API. It
// never contains a secret or a fingerprint.
type CredentialView struct {
	// ID is the credential identifier.
	ID string
	// InboundID is the owning inbound.
	InboundID string
	// Protocol is the credential protocol.
	Protocol core.Protocol
	// RuntimeKey identifies the user inside the core.
	RuntimeKey string
	// DesiredPresent reports the desired presence.
	DesiredPresent bool
	// Assigned reports whether this credential is part of the user's long-lived inbound bindings.
	Assigned bool
	// SyncState is the presence-level synchronization state.
	SyncState SyncState
	// Verified is the credential content comparison state.
	Verified VerifiedState
	// ObservedPresent is the last observed presence, nil when unobserved.
	ObservedPresent *bool
	// Generation is the desired generation of the credential state.
	Generation int64
}

// UserView is a user with its redacted credentials.
type UserView struct {
	// ID is the user identifier.
	ID string
	// DisplayName is the human readable name.
	DisplayName        string
	Username           string
	Role               string
	LoginEnabled       bool
	MustChangePassword bool
	// Status is the business state.
	Status string
	// ExpiresAtMs is the optional expiry timestamp.
	ExpiresAtMs *int64
	// TrafficLimitBytes is the optional quota.
	TrafficLimitBytes *int64
	// ExpiryAction and QuotaAction are the configured policy actions.
	ExpiryAction, QuotaAction string
	// CreatedAtMs and UpdatedAtMs are database-clock timestamps.
	CreatedAtMs, UpdatedAtMs int64
	// Credentials are the user's credentials.
	Credentials []CredentialView
}

// InboundView is the read-only inbound representation exposed by the API.
type InboundView struct {
	// ID, NodeID, Tag describe the inbound.
	ID, NodeID, Tag string
	// Protocol is the served protocol.
	Protocol core.Protocol
	// Enabled reports whether the inbound is rendered.
	Enabled bool
	// ListenAddress and ListenPort describe the listener.
	ListenAddress string
	ListenPort    uint32
}

// ListUsers returns the users and their redacted credentials. A non-empty
// nodeID restricts the result to users with a credential on that node.
func (r *Repository) ListUsers(ctx context.Context, nodeID string) ([]UserView, error) {
	const op = "user.Repository.ListUsers"
	query := `
		SELECT u.id, u.display_name, COALESCE(u.username,''), u.role, u.login_enabled, u.must_change_password, u.status, u.expires_at_ms, u.traffic_limit_bytes,
		       u.expiry_action, u.quota_action, u.created_at_ms, u.updated_at_ms,
		       c.id, c.inbound_id, c.protocol, c.runtime_key, c.desired_present, c.assigned,
		       c.sync_state, c.credential_verified, c.observed_present, c.generation
		FROM users u`
	args := []any{}
	if nodeID != "" {
		query += ` LEFT JOIN user_credentials c ON c.user_id = u.id
			AND c.inbound_id IN (SELECT id FROM inbounds WHERE node_id = ?)
			WHERE u.archived_at_ms IS NULL`
		args = append(args, nodeID)
	} else {
		query += ` LEFT JOIN user_credentials c ON c.user_id = u.id WHERE u.archived_at_ms IS NULL`
	}
	query += ` ORDER BY u.created_at_ms ASC, c.runtime_key ASC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read users: %v", err)
	}
	defer rows.Close()

	order := []string{}
	byID := map[string]*UserView{}
	for rows.Next() {
		var (
			user              UserView
			expires, limit    sql.NullInt64
			credID, inboundID sql.NullString
			protocol          sql.NullString
			runtimeKey        sql.NullString
			desiredPresent    sql.NullInt64
			assigned          sql.NullInt64
			syncState         sql.NullString
			verified          sql.NullString
			observed          sql.NullInt64
			generation        sql.NullInt64
		)
		var loginEnabled, mustChange int
		if err := rows.Scan(&user.ID, &user.DisplayName, &user.Username, &user.Role, &loginEnabled, &mustChange, &user.Status, &expires, &limit,
			&user.ExpiryAction, &user.QuotaAction, &user.CreatedAtMs, &user.UpdatedAtMs,
			&credID, &inboundID, &protocol, &runtimeKey, &desiredPresent, &assigned,
			&syncState, &verified, &observed, &generation); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan user: %v", err)
		}
		user.LoginEnabled = loginEnabled != 0
		user.MustChangePassword = mustChange != 0
		if expires.Valid {
			user.ExpiresAtMs = &expires.Int64
		}
		if limit.Valid {
			user.TrafficLimitBytes = &limit.Int64
		}
		view, ok := byID[user.ID]
		if !ok {
			copy := user
			view = &copy
			byID[user.ID] = view
			order = append(order, user.ID)
		}
		if credID.Valid {
			credential := CredentialView{
				ID: credID.String, InboundID: inboundID.String,
				Protocol: protocolFromDB(protocol.String), RuntimeKey: runtimeKey.String,
				DesiredPresent: desiredPresent.Int64 == 1,
				Assigned:       assigned.Int64 == 1,
				SyncState:      SyncState(syncState.String),
				Verified:       VerifiedState(verified.String),
				Generation:     generation.Int64,
			}
			if observed.Valid {
				value := observed.Int64 == 1
				credential.ObservedPresent = &value
			}
			view.Credentials = append(view.Credentials, credential)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read users: %v", err)
	}
	users := make([]UserView, 0, len(order))
	for _, id := range order {
		users = append(users, *byID[id])
	}
	return users, nil
}

// ListInbounds returns the inbounds for API reads.
func (r *Repository) ListInbounds(ctx context.Context) ([]InboundView, error) {
	const op = "user.Repository.ListInbounds"
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port
		FROM inbounds ORDER BY node_id ASC, tag ASC`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	defer rows.Close()
	var inbounds []InboundView
	for rows.Next() {
		var inbound InboundView
		var protocol string
		if err := rows.Scan(&inbound.ID, &inbound.NodeID, &inbound.Tag, &protocol,
			&inbound.Enabled, &inbound.ListenAddress, &inbound.ListenPort); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan inbound: %v", err)
		}
		inbound.Protocol = protocolFromDB(protocol)
		inbounds = append(inbounds, inbound)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	return inbounds, nil
}

var _ = errors.Is
