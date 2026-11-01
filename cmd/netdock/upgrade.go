package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"netdock/internal/bootstrap"
	"netdock/internal/control"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// runUpgradePrepare freezes a standalone node and issues a one-time
// enrollment token for its existing node ID. It never creates a new node and
// never deletes desired state, revisions, audits, traffic or operations.
func runUpgradePrepare(args []string) {
	fs := flag.NewFlagSet("netdock upgrade prepare", flag.ContinueOnError)
	configPath := fs.String("config", bootstrap.DefaultConfigPath, "path to the control configuration")
	tokenOut := fs.String("token-out", "", "path for the one-time enrollment token (created 0600)")
	ttl := fs.Duration("ttl", time.Hour, "enrollment token lifetime")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *tokenOut == "" {
		fmt.Fprintln(os.Stderr, "--token-out is required")
		os.Exit(2)
	}
	cfg, err := bootstrap.LoadConfigFrom(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cfg.Mode = bootstrap.ModeControl
	db, err := database.Open(database.Config{Path: cfg.DBPath(), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if err := database.Migrate(ctx, db); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var nodes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM nodes`).Scan(&nodes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if nodes != 1 {
		fmt.Fprintln(os.Stderr, "in-place upgrade requires exactly one existing node")
		os.Exit(1)
	}
	var nodeID string
	if err := db.QueryRow(`SELECT id FROM nodes LIMIT 1`).Scan(&nodeID); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	keyring, err := secret.LoadKeyring(cfg.KeysDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	masterKey, err := secret.LoadMasterKey(filepath.Join(cfg.KeysDir, secret.KeyFileName(keyring.ActiveVersion())))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ca, err := control.LoadOrCreateCA(ctx, db, keyring, time.Now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	enrollment, err := control.NewEnrollmentService(db, ca, masterKey, time.Now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	frozen, _ := json.Marshal(map[string]any{
		"frozen": true, "frozen_at_ms": time.Now().UTC().UnixMilli(),
		"node_id": nodeID, "reason": "in-place control/agent upgrade",
	})
	if _, err := db.ExecContext(ctx, `
		INSERT INTO system_settings (key, value_json, updated_at_ms)
		VALUES ('standalone_frozen', ?, CAST(unixepoch('subsec')*1000 AS INTEGER))
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json,
			updated_at_ms = excluded.updated_at_ms`, string(frozen)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	token, plaintext, err := enrollment.CreateToken(ctx, nodeID, "in-place-upgrade", *ttl, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	file, err := os.OpenFile(*tokenOut, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "the token file must not exist and must be writable")
		os.Exit(1)
	}
	if _, err := file.WriteString(plaintext + "\n"); err != nil {
		_ = file.Close()
		_ = os.Remove(*tokenOut)
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := file.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stdout, "node %s frozen for in-place upgrade; enrollment token %s expires %s\n",
		nodeID, token.ID, time.UnixMilli(token.ExpiresAtMs).UTC().Format(time.RFC3339))
	fmt.Fprintf(os.Stdout, "write the Agent config with node_id=%s, enroll it, start the Agent, then start `netdock control`\n", nodeID)
}
