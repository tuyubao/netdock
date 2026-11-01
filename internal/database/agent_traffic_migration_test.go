package database

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"netdock/migrations"
)

// TestAgentTrafficMigrationPreservesExistingGaps applies 0001-0013, inserts a
// reviewed traffic gap, then applies 0014 and proves the table rebuild kept
// the row while adding the Agent-specific reasons and batch table.
func TestAgentTrafficMigrationPreservesExistingGaps(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, testConfig(t))
	prefix := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name >= "0014_" {
			continue
		}
		content, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		prefix[name] = &fstest.MapFile{Data: content}
	}
	if err := migrateFromFS(ctx, db, prefix); err != nil {
		t.Fatalf("migrate prefix: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		VALUES ('n1','n1','xray','127.0.0.1:10085','ACTIVE',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO core_epochs
		(id,node_id,pid,process_started_ms,reason,integrity_status,opened_at_ms)
		VALUES ('e1','n1',1,1,'START','OPEN',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,details_json,created_at_ms)
		VALUES ('g1','n1','e1','UNGRACEFUL_EXIT',1,'{}',1)`); err != nil {
		t.Fatal(err)
	}
	content, err := fs.ReadFile(migrations.FS, "0014_agent_traffic.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateFromFS(ctx, db, fstest.MapFS{
		"0014_agent_traffic.sql": &fstest.MapFile{Data: content},
	}); err != nil {
		t.Fatalf("migrate 0014: %v", err)
	}
	var reason string
	if err := db.QueryRow(`SELECT reason FROM traffic_gaps WHERE id='g1'`).Scan(&reason); err != nil {
		t.Fatalf("preserved gap: %v", err)
	}
	if reason != "UNGRACEFUL_EXIT" {
		t.Fatalf("gap reason = %s", reason)
	}
	if _, err := db.Exec(`INSERT INTO agent_traffic_batches
		(node_id,agent_epoch_id,sequence,sampled_at_ms,payload_sha256,payload_json,state,received_at_ms)
		VALUES ('n1','e1',1,1,'sha','{}','PENDING',1)`); err != nil {
		t.Fatalf("insert agent batch: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO traffic_gaps
		(id,node_id,core_epoch_id,reason,started_at_ms,details_json,created_at_ms)
		VALUES ('g2','n1','e1','AGENT_CACHE_OVERFLOW',1,'{}',1)`); err != nil {
		t.Fatalf("new agent reason was rejected: %v", err)
	}
}
