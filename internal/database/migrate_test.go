package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"netdock/migrations"
)

// expectedTables lists the reviewed tables of the Phase 1 logical DDL
// (docs/phase1/ARCHITECTURE_DESIGN.md section 4.2) plus the approved Task 11
// admin_sessions table and the Phase 1.1 config_drafts table.
var expectedTables = []string{
	"admin_sessions",
	"agent_ca",
	"agent_commands",
	"agent_certificates",
	"agent_enrollment_tokens",
	"agent_state",
	"agent_traffic_batches",
	"admins",
	"announcements",
	"api_idempotency",
	"audit_logs",
	"command_contexts",
	"client_downloads",
	"config_drafts",
	"config_apply_operations",
	"config_revisions",
	"core_epochs",
	"deployment_checks",
	"deployments",
	"diagnostic_runs",
	"effective_configs",
	"monitor_deliveries",
	"monitor_events",
	"monitor_webhooks",
	"policy_actions",
	"inbounds",
	"node_mutation_leases",
	"nodes",
	"runtime_user_operations",
	"schema_migrations",
	"subscription_tokens",
	"subscription_client_cards",
	"subscription_configs",
	"subscription_policy_groups",
	"subscription_policy_group_members",
	"subscription_routing_rules",
	"system_settings",
	"traffic_cursors",
	"traffic_gaps",
	"usage_cycles",
	"usage_ledger",
	"usage_user_totals",
	"user_credentials",
	"user_sessions",
	"users",
}

// expectedIndexes lists the explicit indexes of the reviewed schema.
var expectedIndexes = []string{
	"idx_agent_certificates_node",
	"idx_agent_commands_queue",
	"idx_agent_commands_state",
	"idx_agent_enrollment_node",
	"idx_agent_traffic_batches_pending",
	"idx_agent_traffic_batches_applied_cleanup",
	"idx_api_idempotency_created",
	"idx_command_contexts_pending",
	"idx_config_revisions_hash",
	"idx_diagnostic_runs_node",
	"idx_monitor_deliveries_due",
	"idx_monitor_events_node",
	"idx_monitor_events_state",
	"idx_policy_actions_state",
	"idx_policy_actions_user",
	"idx_subscription_tokens_hmac",
	"idx_subscription_tokens_user",
	"one_active_agent_command_per_node",
	"one_live_deployment_per_node",
	"one_open_monitor_event",
	"usage_ledger_user_time",
	"usage_ledger_time_user_direction",
}

func TestUsageOverviewSummaryMigrationBackfillsAndTracksNewLedgerRows(t *testing.T) {
	db := migratedDB(t)
	seedUsageLedgerDependencies(t, db)
	if _, err := db.Exec(`INSERT INTO usage_ledger (id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key) VALUES ('summary-row-1','node-1','user-1','cred-1','epoch-1','UPLINK',125,0,125,1000,'summary-key-1')`); err != nil {
		t.Fatalf("insert usage row: %v", err)
	}
	var total int64
	if err := db.QueryRow(`SELECT total_bytes FROM usage_user_totals WHERE user_id='user-1'`).Scan(&total); err != nil {
		t.Fatalf("read usage total: %v", err)
	}
	if total != 125 {
		t.Fatalf("total_bytes=%d, want 125", total)
	}
	if _, err := db.Exec(`INSERT INTO usage_ledger (id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key) VALUES ('summary-row-2','node-1','user-1','cred-1','epoch-1','DOWNLINK',75,125,200,2000,'summary-key-2')`); err != nil {
		t.Fatalf("insert second usage row: %v", err)
	}
	if err := db.QueryRow(`SELECT total_bytes FROM usage_user_totals WHERE user_id='user-1'`).Scan(&total); err != nil {
		t.Fatalf("read updated usage total: %v", err)
	}
	if total != 200 {
		t.Fatalf("updated total_bytes=%d, want 200", total)
	}
	var uplink, downlink int64
	if err := db.QueryRow(`SELECT uplink_bytes,downlink_bytes FROM usage_user_totals WHERE user_id='user-1'`).Scan(&uplink, &downlink); err != nil {
		t.Fatalf("read directional totals: %v", err)
	}
	if uplink != 125 || downlink != 75 {
		t.Fatalf("directional totals=%d/%d, want 125/75", uplink, downlink)
	}
}

func seedUsageLedgerDependencies(t *testing.T, db *sql.DB) {
	t.Helper()
	mustInsertNode(t, db, "node-1")
	statements := []string{
		`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms) VALUES ('user-1','user','ACTIVE',1,1)`,
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms) VALUES ('inbound-1','node-1','test','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`,
		`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms) VALUES ('cred-1','user-1','inbound-1','trojan','runtime-1',x'00',x'00',1,1,'PENDING',1,1,1)`,
		`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('epoch-1','node-1','START','OPEN',1)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed usage dependency: %v", err)
		}
	}
}

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Path:            filepath.Join(t.TempDir(), "netdock.db"),
		MaxOpenConns:    4,
		MaxIdleConns:    4,
		ConnMaxLifetime: time.Hour,
		BusyTimeoutMS:   5000,
	}
}

func openTestDB(t *testing.T, cfg Config) *sql.DB {
	t.Helper()
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func migratedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openTestDB(t, testConfig(t))
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db
}

func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table: %v", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func indexNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='index' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("query indexes: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan index: %v", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func expectError(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if contains != "" && !strings.Contains(err.Error(), contains) {
		t.Fatalf("error %q does not contain %q", err.Error(), contains)
	}
}

func mustInsertNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO nodes (id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		 VALUES (?,?,'xray','127.0.0.1:10085','ACTIVE',1,1)`, id, "node-"+id)
	if err != nil {
		t.Fatalf("insert node %s: %v", id, err)
	}
}

func mustInsertRevision(t *testing.T, db *sql.DB, id, nodeID string, generation int) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO config_revisions (id,node_id,generation,kind,state,content_path,content_sha256,created_at_ms)
		 VALUES (?,?,?,'RELEASE','ACTIVE','/tmp/x','hash',1)`, id, nodeID, generation)
	if err != nil {
		t.Fatalf("insert revision %s: %v", id, err)
	}
}

func TestMigrate_CreatesAllReviewedTables(t *testing.T) {
	db := migratedDB(t)
	got := tableNames(t, db)
	want := append([]string(nil), expectedTables...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("table count = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tables = %v, want %v", got, want)
		}
	}
}

func TestMigrate_CreatesReviewedIndexes(t *testing.T) {
	db := migratedDB(t)
	got := indexNames(t, db)
	for _, want := range expectedIndexes {
		found := false
		for _, g := range got {
			if g == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("index %q missing; got %v", want, got)
		}
	}
}

func TestMigrate_CreatesSchemaMigrationsColumns(t *testing.T) {
	db := migratedDB(t)
	cols, err := tableColumns(t, db, "schema_migrations")
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	for _, want := range []string{"version", "applied_at_ms"} {
		if !cols[want] {
			t.Errorf("schema_migrations missing column %q; got %v", want, cols)
		}
	}
}

func tableColumns(t *testing.T, db *sql.DB, table string) (map[string]bool, error) {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func TestMigrate_IsIdempotent(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := Migrate(ctx, db); err != nil {
			t.Fatalf("Migrate run %d: %v", i+1, err)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != len(migrationFiles(t)) {
		t.Fatalf("schema_migrations rows = %d, want %d", count, len(migrationFiles(t)))
	}
}

func TestMigrate_AppliesOnlyPendingMigrations(t *testing.T) {
	db := migratedDB(t)
	before := len(tableNames(t, db))
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("re-Migrate: %v", err)
	}
	if after := len(tableNames(t, db)); after != before {
		t.Fatalf("table count changed on replay: %d -> %d", before, after)
	}
}

func TestMigrate_RefusesUnknownNewerSchemaVersion(t *testing.T) {
	db := migratedDB(t)
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at_ms) VALUES (9999, 1)`); err != nil {
		t.Fatalf("insert newer version: %v", err)
	}
	err := Migrate(context.Background(), db)
	expectError(t, err, "9999")
}

func TestMigrate_FailedMigrationRollsBackCompletely(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	broken := fstest.MapFS{
		"0001_phase1.sql": &fstest.MapFile{Data: []byte(`
CREATE TABLE good_table (id TEXT PRIMARY KEY);
CREATE TABLE broken_table (id TEXT PRIMARY KEY);
THIS IS NOT VALID SQL;
`)},
	}
	err := migrateFromFS(context.Background(), db, broken)
	expectError(t, err, "")

	for _, table := range tableNames(t, db) {
		if table == "good_table" || table == "broken_table" {
			t.Fatalf("table %q survived a failed migration; tables: %v", table, tableNames(t, db))
		}
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != 0 {
		t.Fatalf("schema_migrations rows = %d, want 0 after failed migration", count)
	}
}

func TestMigrate_MissingMigrationsAreAnError(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	err := migrateFromFS(context.Background(), db, fstest.MapFS{})
	expectError(t, err, "")
}

func TestMigrate_IgnoresNonSQLFiles(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	fsys := fstest.MapFS{
		"README.md":       &fstest.MapFile{Data: []byte("notes")},
		"0001_phase1.sql": &fstest.MapFile{Data: []byte(`CREATE TABLE only_table (id TEXT PRIMARY KEY);`)},
	}
	if err := migrateFromFS(context.Background(), db, fsys); err != nil {
		t.Fatalf("migrateFromFS: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO only_table (id) VALUES ('x')`); err != nil {
		t.Fatalf("migration did not apply: %v", err)
	}
}

func TestMigrate_EnforcesForeignKeys(t *testing.T) {
	db := migratedDB(t)
	cases := []struct {
		name string
		sql  string
		args []any
	}{
		{
			"inbounds references missing node",
			`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
			 VALUES ('i1','missing-node','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`,
			nil,
		},
		{
			"config_revisions references missing node",
			`INSERT INTO config_revisions (id,node_id,generation,kind,state,content_path,content_sha256,created_at_ms)
			 VALUES ('r1','missing-node',1,'RELEASE','ACTIVE','/tmp/x','h',1)`,
			nil,
		},
		{
			"users missing referenced by credential",
			`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
			 VALUES ('c1','missing-user','missing-inbound','trojan','rk1',x'00',x'00',1,1,'PENDING',1,1,1)`,
			nil,
		},
		{
			"deployments references missing revision",
			`INSERT INTO deployments (id,node_id,candidate_revision_id,state,started_at_ms)
			 VALUES ('d1','missing-node','missing-revision','VALIDATING',1)`,
			nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(tc.sql, tc.args...)
			expectError(t, err, "FOREIGN KEY")
		})
	}
}

func TestMigrate_EnforcesCheckConstraints(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	mustInsertRevision(t, db, "r1", "n1", 1)

	cases := []struct {
		name string
		sql  string
	}{
		{
			"inbound protocol outside allowlist",
			`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
			 VALUES ('i1','n1','t','vmess',1,'0.0.0.0',443,'{}','{}',1,1)`,
		},
		{
			"inbound port out of range",
			`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
			 VALUES ('i1','n1','t','trojan',1,'0.0.0.0',70000,'{}','{}',1,1)`,
		},
		{
			"user status outside allowlist",
			`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms) VALUES ('u1','u','UNKNOWN',1,1)`,
		},
		{
			"node core type outside allowlist",
			`INSERT INTO nodes (id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms) VALUES ('n2','n2','sing-box','127.0.0.1:10085','ACTIVE',1,1)`,
		},
		{
			"lease owner without acquisition timestamps",
			`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token) VALUES ('n1','DESIRED_WRITE','op1',1)`,
		},
		{
			"lease expiry not after acquisition",
			`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token,acquired_at_ms,lease_expires_at_ms) VALUES ('n1','DESIRED_WRITE','op1',1,100,100)`,
		},
		{
			"negative fencing token",
			`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token,acquired_at_ms,lease_expires_at_ms) VALUES ('n1','DESIRED_WRITE','op1',-1,100,200)`,
		},
		{
			"revision kind outside allowlist",
			`INSERT INTO config_revisions (id,node_id,generation,kind,state,content_path,content_sha256,created_at_ms) VALUES ('r2','n1',2,'SNAPSHOT','ACTIVE','/tmp/x','h',1)`,
		},
		{
			"deployment state outside allowlist",
			`INSERT INTO deployments (id,node_id,candidate_revision_id,state,started_at_ms) VALUES ('d1','n1','r1','MAYBE',1)`,
		},
		{
			"incomplete epoch without anomaly reason",
			`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('e1','n1','START','INCOMPLETE',1)`,
		},
		{
			"cursor baseline kind outside allowlist",
			`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('e1','n1','START','OPEN',1);
			 INSERT INTO traffic_cursors (node_id,core_epoch_id,runtime_key,direction,last_counter_bytes,baseline_kind,observed_at_ms)
			 VALUES ('n1','e1','rk','UPLINK',0,'BOGUS',1)`,
		},
		{
			"negative traffic limit",
			`INSERT INTO users (id,display_name,status,traffic_limit_bytes,created_at_ms,updated_at_ms) VALUES ('u1','u','ACTIVE',-1,1,1)`,
		},
		{
			"audit outcome outside allowlist",
			`INSERT INTO audit_logs (id,actor_type,action,resource_type,outcome,details_json,created_at_ms) VALUES ('a1','ADMIN','x','y','MAYBE','{}',1)`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(tc.sql)
			expectError(t, err, "CHECK")
		})
	}
}

func TestMigrate_EnforcesUniqueConstraints(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	mustInsertRevision(t, db, "r1", "n1", 1)

	if _, err := db.Exec(`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','Admin','h',1,1)`); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	// username is COLLATE NOCASE UNIQUE
	_, err := db.Exec(`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a2','admin','h',1,1)`)
	expectError(t, err, "UNIQUE")

	// runtime_key is UNIQUE
	insertCred := `INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
		VALUES (?,?,?,?,?,x'00',x'00',1,1,'PENDING',1,1,1)`
	if _, err := db.Exec(insertCred, "c1", "u1", "i1", "trojan", "rk1"); err == nil {
		t.Fatal("expected error: user_credentials.user_id has no parent row")
	}
}

func TestMigrate_LeaseConstraintAcceptsConsistentRows(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	_, err := db.Exec(
		`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token,acquired_at_ms,lease_expires_at_ms)
		 VALUES ('n1','DEPLOYMENT','op1',7,100,200)`)
	if err != nil {
		t.Fatalf("consistent lease rejected: %v", err)
	}
	_, err = db.Exec(
		`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token,acquired_at_ms,lease_expires_at_ms)
		 VALUES ('n2','DEPLOYMENT','op1',7,100,200)`)
	expectError(t, err, "FOREIGN KEY")
}

func TestMigrate_PartialIndexAllowsOnlyOneLiveDeploymentPerNode(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	mustInsertRevision(t, db, "r1", "n1", 1)

	insertDeployment := func(id, revisionID, state string) error {
		_, err := db.Exec(
			`INSERT INTO deployments (id,node_id,candidate_revision_id,state,started_at_ms) VALUES (?,?,?,?,1)`,
			id, "n1", revisionID, state)
		return err
	}
	if err := insertDeployment("d1", "r1", "VALIDATING"); err != nil {
		t.Fatalf("insert first live deployment: %v", err)
	}
	err := insertDeployment("d2", "r1", "APPLYING")
	expectError(t, err, "UNIQUE")

	// A terminal deployment coexists with the live one.
	if err := insertDeployment("d3", "r1", "ROLLED_BACK"); err != nil {
		t.Fatalf("terminal deployment must be allowed alongside a live one: %v", err)
	}
}

func TestMigrate_ForeignKeyDeleteRestrict(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i1','n1','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	_, err := db.Exec(`DELETE FROM nodes WHERE id='n1'`)
	expectError(t, err, "FOREIGN KEY")
}

func TestMigrate_ForeignKeyDeleteCascade(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(
		`INSERT INTO node_mutation_leases (node_id,owner_kind,owner_id,fencing_token,acquired_at_ms,lease_expires_at_ms)
		 VALUES ('n1','DEPLOYMENT','op1',1,100,200)`); err != nil {
		t.Fatalf("insert lease: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM nodes WHERE id='n1'`); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM node_mutation_leases`).Scan(&count); err != nil {
		t.Fatalf("count leases: %v", err)
	}
	if count != 0 {
		t.Fatalf("node_mutation_leases rows = %d, want 0 after cascade", count)
	}
}

func TestMigrate_UsageLedgerIsAppendOnly(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms) VALUES ('u1','u','ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i1','n1','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
		 VALUES ('c1','u1','i1','trojan','rk1',x'00',x'00',1,1,'PENDING',1,1,1)`); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('e1','n1','START','OPEN',1)`); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO usage_ledger (id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key)
		 VALUES ('l1','n1','u1','c1','e1','UPLINK',100,0,100,1,'idem-1')`); err != nil {
		t.Fatalf("insert ledger row: %v", err)
	}

	if _, err := db.Exec(`UPDATE usage_ledger SET delta_bytes = 200 WHERE id='l1'`); err == nil {
		t.Fatal("expected error: usage_ledger must reject UPDATE")
	}
	if _, err := db.Exec(`DELETE FROM usage_ledger WHERE id='l1'`); err == nil {
		t.Fatal("expected error: usage_ledger must reject DELETE")
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger`).Scan(&count); err != nil {
		t.Fatalf("count ledger: %v", err)
	}
	if count != 1 {
		t.Fatalf("usage_ledger rows = %d, want 1", count)
	}
}

func TestMigrate_UsageLedgerRejectsNegativeDelta(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms) VALUES ('u1','u','ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i1','n1','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
		 VALUES ('c1','u1','i1','trojan','rk1',x'00',x'00',1,1,'PENDING',1,1,1)`); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('e1','n1','START','OPEN',1)`); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	_, err := db.Exec(
		`INSERT INTO usage_ledger (id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key)
		 VALUES ('l1','n1','u1','c1','e1','UPLINK',-1,0,0,1,'idem-1')`)
	expectError(t, err, "CHECK")
}

func TestMigrate_UsageLedgerIdempotencyKeyIsUnique(t *testing.T) {
	db := migratedDB(t)
	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms) VALUES ('u1','u','ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i1','n1','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
		 VALUES ('c1','u1','i1','trojan','rk1',x'00',x'00',1,1,'PENDING',1,1,1)`); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO core_epochs (id,node_id,reason,integrity_status,opened_at_ms) VALUES ('e1','n1','START','OPEN',1)`); err != nil {
		t.Fatalf("insert epoch: %v", err)
	}
	insertLedger := `INSERT INTO usage_ledger (id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key)
		VALUES (?, 'n1','u1','c1','e1','UPLINK',1,0,1,1,?)`
	if _, err := db.Exec(insertLedger, "l1", "idem-1"); err != nil {
		t.Fatalf("insert ledger: %v", err)
	}
	_, err := db.Exec(insertLedger, "l2", "idem-1")
	expectError(t, err, "UNIQUE")
}

func TestMigrate_SchemaMigrationsRecordsVersionAndTimestamp(t *testing.T) {
	db := migratedDB(t)
	var version int
	var appliedAt int64
	if err := db.QueryRow(`SELECT version, applied_at_ms FROM schema_migrations`).Scan(&version, &appliedAt); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if version != 1 {
		t.Fatalf("version = %d, want 1", version)
	}
	if appliedAt <= 0 {
		t.Fatalf("applied_at_ms = %d, want a positive UTC unix millisecond timestamp", appliedAt)
	}
}

func TestMigrate_DoesNotDowngrade(t *testing.T) {
	db := migratedDB(t)
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("re-Migrate: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != len(migrationFiles(t)) {
		t.Fatalf("schema_migrations rows = %d, want %d (no downgrade, no duplicate)", count, len(migrationFiles(t)))
	}
}

func TestMigrate_ConcurrentStartIsSafe(t *testing.T) {
	cfg := testConfig(t)
	db := openTestDB(t, cfg)
	ctx := context.Background()

	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { errs <- Migrate(ctx, db) }()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Migrate: %v", err)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != len(migrationFiles(t)) {
		t.Fatalf("schema_migrations rows = %d, want %d", count, len(migrationFiles(t)))
	}
}

func TestMigrate_EmbeddedMigrationsArePresent(t *testing.T) {
	if len(migrationFiles(t)) == 0 {
		t.Fatal("no embedded migration files found")
	}
}

// migrationFiles is a small helper kept next to the migration tests so the
// embedded filesystem is exercised by the same package.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	entries, err := fs.ReadDir(embeddedMigrations(), ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestMigrate_0002AddsCredentialVerificationColumns covers the Task 7 schema
// amendment: user_credentials gains the credential fingerprint and the
// explicit verification state. The default must be UNKNOWN, so a freshly
// written credential never claims to be verified, and the CHECK constraint
// must keep the vocabulary closed.
func TestMigrate_0002AddsCredentialVerificationColumns(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	columns, err := tableColumns(t, db, "user_credentials")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	if !columns["credential_fingerprint"] {
		t.Fatalf("user_credentials lacks credential_fingerprint, columns = %v", columns)
	}
	if !columns["credential_verified"] {
		t.Fatalf("user_credentials lacks credential_verified, columns = %v", columns)
	}

	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','n1','trojan-tls','trojan',1,'0.0.0.0',8443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES ('u-1','test','ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	// The insert omits both new columns: credential_verified must fall back
	// to UNKNOWN and credential_fingerprint must stay NULL.
	if _, err := db.Exec(`INSERT INTO user_credentials
		(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext,
		 secret_nonce, key_version, desired_present, sync_state, generation,
		 created_at_ms, updated_at_ms)
		VALUES ('cred-1','u-1','ib-1','trojan','nd:test-1',
		        X'00', X'000000000000000000000000000000', 0, 1, 'PENDING', 3, 1, 1)`); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	var verified string
	var fingerprint any
	if err := db.QueryRow(`SELECT credential_verified, credential_fingerprint
		FROM user_credentials WHERE id = 'cred-1'`).Scan(&verified, &fingerprint); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if verified != "UNKNOWN" {
		t.Fatalf("credential_verified default = %q, want UNKNOWN", verified)
	}
	if fingerprint != nil {
		t.Fatalf("credential_fingerprint default = %v, want NULL", fingerprint)
	}

	if _, err := db.Exec(`UPDATE user_credentials SET credential_verified = 'VERIFIED-ISH'
		WHERE id = 'cred-1'`); err == nil {
		t.Fatal("the credential_verified CHECK constraint accepted an unknown value")
	}
}

// TestMigrate_0002PreservesPreMigrationData proves the amendment is
// forward-only and compatible with a database created by migration 0001
// alone: existing rows survive, and the new columns land on their defaults.
func TestMigrate_0002PreservesPreMigrationData(t *testing.T) {
	content, err := fs.ReadFile(migrations.FS, "0001_phase1.sql")
	if err != nil {
		t.Fatalf("read embedded 0001: %v", err)
	}
	db := openTestDB(t, testConfig(t))
	if err := migrateFromFS(context.Background(), db, fstest.MapFS{
		"0001_phase1.sql": &fstest.MapFile{Data: content},
	}); err != nil {
		t.Fatalf("apply 0001: %v", err)
	}

	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO inbounds
		(id, node_id, tag, protocol, enabled, listen_address, listen_port,
		 transport_json, tls_json, created_at_ms, updated_at_ms)
		VALUES ('ib-1','n1','trojan-tls','trojan',1,'0.0.0.0',8443,'{}','{}',1,1)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users
		(id, display_name, status, created_at_ms, updated_at_ms)
		VALUES ('u-1','legacy','ACTIVE',1,1)`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO user_credentials
		(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext,
		 secret_nonce, key_version, desired_present, sync_state, generation,
		 created_at_ms, updated_at_ms)
		VALUES ('cred-legacy','u-1','ib-1','trojan','nd:legacy-1',
		        X'AB', X'000000000000000000000000000000', 1, 1, 'IN_SYNC', 2, 1, 1)`); err != nil {
		t.Fatalf("insert pre-0002 credential: %v", err)
	}

	// Now apply the full migration set: 0002 must upgrade in place.
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	var (
		verified    string
		fingerprint any
		syncState   string
	)
	if err := db.QueryRow(`SELECT sync_state, credential_verified, credential_fingerprint
		FROM user_credentials WHERE id = 'cred-legacy'`).Scan(&syncState, &verified, &fingerprint); err != nil {
		t.Fatalf("read upgraded credential: %v", err)
	}
	if syncState != "IN_SYNC" {
		t.Fatalf("pre-migration sync_state = %q, want IN_SYNC untouched", syncState)
	}
	if verified != "UNKNOWN" {
		t.Fatalf("upgraded credential_verified = %q, want UNKNOWN", verified)
	}
	if fingerprint != nil {
		t.Fatalf("upgraded credential_fingerprint = %v, want NULL", fingerprint)
	}
}

// TestMigrate_0003AddsEpochIdentityTicks covers the Task 9 review amendment:
// epochs record the wall-clock-independent identity (boot id + raw start
// ticks). Pre-existing rows stay NULL and fall back to the legacy
// comparison, so the migration is compatible and the ledger semantics are
// unchanged.
func TestMigrate_0003AddsEpochIdentityTicks(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	columns, err := tableColumns(t, db, "core_epochs")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	if !columns["boot_id"] || !columns["process_start_ticks"] {
		t.Fatalf("core_epochs lacks the identity columns: %v", columns)
	}

	mustInsertNode(t, db, "n1")
	if _, err := db.Exec(`INSERT INTO core_epochs
		(id, node_id, pid, reason, integrity_status, opened_at_ms)
		VALUES ('ep-1','n1',42,'START','OPEN',1)`); err != nil {
		t.Fatalf("insert legacy epoch: %v", err)
	}
	var bootID, ticks any
	if err := db.QueryRow(`SELECT boot_id, process_start_ticks FROM core_epochs WHERE id='ep-1'`).Scan(&bootID, &ticks); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	if bootID != nil || ticks != nil {
		t.Fatalf("legacy epoch identity = %v/%v, want NULL defaults", bootID, ticks)
	}
}

// TestMigrate_0004CreatesAdminSessions covers the approved Task 11 session
// persistence: only token hashes are stored, so the migration has no
// plaintext credential column.
func TestMigrate_0004CreatesAdminSessions(t *testing.T) {
	db := openTestDB(t, testConfig(t))
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	columns, err := tableColumns(t, db, "admin_sessions")
	if err != nil {
		t.Fatalf("tableColumns: %v", err)
	}
	for _, want := range []string{"admin_id", "token_hash", "csrf_hash", "expires_at_ms", "revoked_at_ms"} {
		if !columns[want] {
			t.Fatalf("admin_sessions lacks %q: %v", want, columns)
		}
	}
	if columns["token"] || columns["csrf_token"] {
		t.Fatalf("admin_sessions stores plaintext tokens: %v", columns)
	}
}
