package user

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"

	"netdock/internal/core"
)

// SubscriptionProxy is the minimal credential material a subscription
// encoder needs. It exists only in memory and is never persisted or logged.
type SubscriptionProxy struct {
	// InboundID and InboundTag identify the controlled inbound.
	InboundID, InboundTag string
	// NodeID is the owning node.
	NodeID string
	// Protocol is the credential protocol.
	Protocol core.Protocol
	// AdvertisedHost and AdvertisedPort are the operator-published public
	// endpoint. Empty/NULL means "not published".
	AdvertisedHost string
	AdvertisedPort *uint32
	// ServerName and ALPN come from the inbound TLS reference.
	ServerName string
	ALPN       []string
	// Secret is the decrypted credential. It must never leave memory.
	Secret string
}

// SubscriptionMaterial is the authoritative material of one user.
type SubscriptionMaterial struct {
	UserID      string
	DisplayName string
	Status      string
	Proxies     []SubscriptionProxy
}

// SubscriptionMaterial reads the enabled, desired-present credentials of a
// user together with the explicitly published endpoint metadata. It never
// falls back to a bind address. The caller decides how to represent missing
// endpoint metadata.
func (r *Repository) SubscriptionMaterial(ctx context.Context, userID string) (*SubscriptionMaterial, error) {
	const op = "user.Repository.SubscriptionMaterial"
	if r.cipher == nil {
		return nil, core.NewError(core.ErrInternal, op, "no cipher configured")
	}
	var material SubscriptionMaterial
	err := r.db.QueryRowContext(ctx,
		`SELECT id, display_name, status FROM users WHERE id = ?`, userID).Scan(
		&material.UserID, &material.DisplayName, &material.Status)
	if err == sql.ErrNoRows {
		return nil, core.NewErrorf(core.ErrNotFound, op, "user %q does not exist", userID)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read user: %v", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id, c.protocol, c.secret_ciphertext, c.secret_nonce, c.key_version,
		       i.id, i.tag, i.advertised_port, i.tls_json,
		       n.id, COALESCE(n.advertised_host, '')
		FROM user_credentials c
		JOIN inbounds i ON i.id = c.inbound_id
		JOIN nodes n ON n.id = i.node_id
		WHERE c.user_id = ? AND c.desired_present = 1 AND i.enabled = 1
		ORDER BY i.tag ASC, c.id ASC`, userID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read subscription credentials: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			proxy             SubscriptionProxy
			credentialID      string
			protocol          string
			ciphertext, nonce []byte
			keyVersion        int
			advertisedPort    sql.NullInt64
			tlsRaw            []byte
		)
		if err := rows.Scan(&credentialID, &protocol, &ciphertext, &nonce, &keyVersion,
			&proxy.InboundID, &proxy.InboundTag, &advertisedPort, &tlsRaw,
			&proxy.NodeID, &proxy.AdvertisedHost); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan subscription credential: %v", err)
		}
		if keyVersion != r.cipher.KeyVersion() {
			return nil, core.NewError(core.ErrInternal, op,
				"a subscription credential was sealed with a non-active key version")
		}
		secret, err := r.cipher.Open(ciphertext, nonce, []byte(credentialID))
		if err != nil {
			return nil, core.NewError(core.ErrInternal, op, "decrypt subscription credential")
		}
		proxy.Protocol = protocolFromDB(protocol)
		proxy.Secret = string(secret)
		if advertisedPort.Valid {
			port := uint32(advertisedPort.Int64)
			proxy.AdvertisedPort = &port
		}
		var parsed tlsJSON
		if err := json.Unmarshal(tlsRaw, &parsed); err == nil {
			proxy.ServerName = strings.TrimSpace(parsed.ServerName)
			proxy.ALPN = append([]string(nil), parsed.ALPN...)
			sort.Strings(proxy.ALPN)
		}
		material.Proxies = append(material.Proxies, proxy)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read subscription credentials: %v", err)
	}
	return &material, nil
}
