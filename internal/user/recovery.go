package user

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"netdock/internal/core"
	"netdock/internal/database"
)

// This file maps the SQLite desired state into the kernel independent
// DesiredConfig the renderer and the recovery checkpoint consume. It is the
// only bridge between the user tables and the rendered recovery
// configuration.
//
// The tls_json and transport_json columns use the following reviewed shapes
// (defined here because no earlier task wrote inbound rows):
//
//	tls_json:       {"enabled":true,"serverName":"example.com",
//	                 "certificateFile":"/path/cert.pem","keyFile":"/path/key.pem",
//	                 "alpn":["h2","http/1.1"]}
//	transport_json: {"network":"tcp","security":"tls"}
//
// Phase 1 only renders TCP + TLS; a row that does not match the shape makes
// the snapshot fail closed instead of guessing.

type tlsJSON struct {
	Enabled         *bool    `json:"enabled"`
	ServerName      string   `json:"serverName"`
	CertificateRef  string   `json:"certificateRef"`
	KeyRef          string   `json:"keyRef"`
	CertificateFile string   `json:"certificateFile"`
	KeyFile         string   `json:"keyFile"`
	ALPN            []string `json:"alpn"`
}

// snapshotDesiredTx reads the complete desired configuration of a node at
// its current generation. Only enabled inbounds and desired-present
// credentials are rendered; the credentials are decrypted for the renderer.
func (r *Repository) snapshotDesiredTx(ctx context.Context, tx *sql.Tx, nodeID string) (*DesiredSnapshot, error) {
	generation, err := r.generationTx(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port, transport_json, tls_json
		FROM inbounds WHERE node_id = ? AND enabled = 1 ORDER BY tag ASC`, nodeID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "read inbounds: %v", err)
	}
	var inbounds []*Inbound
	for rows.Next() {
		inbound := &Inbound{}
		var protocol string
		if err := rows.Scan(&inbound.ID, &inbound.NodeID, &inbound.Tag, &protocol, &inbound.Enabled,
			&inbound.ListenAddress, &inbound.ListenPort, &inbound.TransportJSON, &inbound.TLSJSON); err != nil {
			rows.Close()
			return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "scan inbound: %v", err)
		}
		inbound.Protocol = protocolFromDB(protocol)
		inbounds = append(inbounds, inbound)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "read inbounds: %v", err)
	}
	rows.Close()

	config := core.DesiredConfig{Revision: fmt.Sprintf("desired-g%d", generation)}
	for _, inbound := range inbounds {
		users, err := r.snapshotInboundUsersTx(ctx, tx, inbound)
		if err != nil {
			return nil, err
		}
		config.Inbounds = append(config.Inbounds, users)
	}
	return &DesiredSnapshot{NodeID: nodeID, Generation: generation, Config: config}, nil
}

// snapshotInboundUsersTx renders one inbound with its desired users.
func (r *Repository) snapshotInboundUsersTx(ctx context.Context, tx *sql.Tx, inbound *Inbound) (core.DesiredInbound, error) {
	desired := core.DesiredInbound{
		Tag:           inbound.Tag,
		Protocol:      inbound.Protocol,
		ListenAddress: inbound.ListenAddress,
		Port:          inbound.ListenPort,
		Enabled:       inbound.Enabled,
	}
	tlsConfig, err := parseTLSConfig(inbound.TLSJSON)
	if err != nil {
		return core.DesiredInbound{}, core.NewErrorf(core.ErrInvalidArgument, "user.Repository.snapshotDesired",
			"inbound %q: %v", inbound.Tag, err)
	}
	desired.TLS = tlsConfig

	rows, err := tx.QueryContext(ctx, credentialColumns+`
		WHERE inbound_id = ? AND desired_present = 1 ORDER BY runtime_key ASC`, inbound.ID)
	if err != nil {
		return core.DesiredInbound{}, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "read credentials: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		cred := &Credential{}
		if err := scanCredential(rows, cred, false); err != nil {
			return core.DesiredInbound{}, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "scan credential: %v", err)
		}
		if err := r.openSecretInTx(ctx, tx, cred); err != nil {
			return core.DesiredInbound{}, err
		}
		desired.Users = append(desired.Users, core.DesiredUser{
			RuntimeKey: cred.RuntimeKey,
			// Phase 1 renders every user at policy level 0; a per-user
			// level column is not part of the reviewed schema yet.
			Level:   0,
			Enabled: true,
			Credential: core.CredentialMaterial{
				Protocol: cred.Protocol,
				Secret:   string(cred.Secret),
				// Flow and encryption columns do not exist yet; VLESS
				// users render without flow.
			},
		})
	}
	if err := rows.Err(); err != nil {
		return core.DesiredInbound{}, core.NewErrorf(core.ErrUnavailable, "user.Repository.snapshotDesired", "read credentials: %v", err)
	}
	return desired, nil
}

// openSecretInTx decrypts a credential inside the caller's transaction.
func (r *Repository) openSecretInTx(ctx context.Context, tx *sql.Tx, cred *Credential) error {
	var (
		ciphertext []byte
		nonce      []byte
		keyVersion int
	)
	err := tx.QueryRowContext(ctx, `
		SELECT secret_ciphertext, secret_nonce, key_version FROM user_credentials WHERE id = ?`,
		cred.ID).Scan(&ciphertext, &nonce, &keyVersion)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.openSecretInTx", "read ciphertext: %v", err)
	}
	if keyVersion != r.cipher.KeyVersion() {
		return core.NewErrorf(core.ErrInternal, "user.Repository.openSecretInTx",
			"credential was sealed with key version %d, active version is %d", keyVersion, r.cipher.KeyVersion())
	}
	plaintext, err := r.cipher.Open(ciphertext, nonce, []byte(cred.ID))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "user.Repository.openSecretInTx", "decrypt secret: %v", err)
	}
	cred.Secret = plaintext
	return nil
}

// SnapshotDesired is the exported form of snapshotDesiredTx for callers that
// need a consistent snapshot outside a transaction.
func (r *Repository) SnapshotDesired(ctx context.Context, nodeID string) (*DesiredSnapshot, error) {
	var snapshot *DesiredSnapshot
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error
		snapshot, err = r.snapshotDesiredTx(ctx, tx, nodeID)
		return err
	})
	return snapshot, err
}

// parseTLSConfig validates the tls_json shape of an inbound. A row that does
// not carry TLS material fails the snapshot: Phase 1 serves Trojan and
// VLESS over TLS only.
func parseTLSConfig(raw []byte) (core.TLSConfig, error) {
	if len(raw) == 0 {
		return core.TLSConfig{}, errors.New("tls_json is empty")
	}
	var parsed tlsJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return core.TLSConfig{}, fmt.Errorf("tls_json is not valid JSON: %w", err)
	}
	if parsed.Enabled == nil {
		return core.TLSConfig{}, errors.New("tls_json has no enabled field")
	}
	if !*parsed.Enabled {
		return core.TLSConfig{}, errors.New("TLS must be enabled")
	}
	if (parsed.CertificateFile == "" || parsed.KeyFile == "") &&
		(parsed.CertificateRef == "" || parsed.KeyRef == "") {
		return core.TLSConfig{}, errors.New("tls_json must name controlled TLS references or local files")
	}
	alpn := append([]string(nil), parsed.ALPN...)
	sort.Strings(alpn)
	return core.TLSConfig{
		Enabled:         true,
		ServerName:      parsed.ServerName,
		CertificatePath: parsed.CertificateFile,
		KeyPath:         parsed.KeyFile,
		CertificateRef:  parsed.CertificateRef,
		KeyRef:          parsed.KeyRef,
		ALPN:            alpn,
	}, nil
}
