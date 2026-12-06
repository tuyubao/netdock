package database

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"netdock/migrations"
)

func TestTrafficCompactionMigrationDropsPayloadsAndCoalescesFalseGaps(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, testConfig(t))
	prefix := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name >= "0029_" {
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
	mustInsertNode(t, db, "node-1")
	if _, err := db.Exec(`INSERT INTO core_epochs
		(id,node_id,pid,process_started_ms,reason,integrity_status,opened_at_ms)
		VALUES ('epoch-1','node-1',1,1,'START','OPEN',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_traffic_batches
		(node_id,agent_epoch_id,sequence,sampled_at_ms,payload_sha256,payload_json,state,received_at_ms,applied_at_ms)
		VALUES ('node-1','agent-epoch',1,1,'sha','{"large":"payload"}','APPLIED',1,2)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id      string
		started int
	}{{"gap-1", 10}, {"gap-2", 20}} {
		if _, err := db.Exec(`INSERT INTO traffic_gaps
			(id,node_id,core_epoch_id,reason,started_at_ms,ended_at_ms,details_json,created_at_ms)
			VALUES (?,'node-1','epoch-1','AGENT_SEQUENCE_GAP',?,?,'{"duplicate":true}',?)`,
			row.id, row.started, row.started+5, row.started); err != nil {
			t.Fatal(err)
		}
	}
	content, err := fs.ReadFile(migrations.FS, "0029_compact_traffic_diagnostics.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateFromFS(ctx, db, fstest.MapFS{
		"0029_compact_traffic_diagnostics.sql": &fstest.MapFile{Data: content},
	}); err != nil {
		t.Fatalf("migrate 0029: %v", err)
	}
	var payload string
	if err := db.QueryRow(`SELECT payload_json FROM agent_traffic_batches`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload != "{}" {
		t.Fatalf("payload=%q, want compact marker", payload)
	}
	var count, started, ended int
	if err := db.QueryRow(`SELECT COUNT(*), MIN(started_at_ms), MAX(ended_at_ms)
		FROM traffic_gaps WHERE reason='AGENT_SEQUENCE_GAP'`).Scan(&count, &started, &ended); err != nil {
		t.Fatal(err)
	}
	if count != 1 || started != 10 || ended != 25 {
		t.Fatalf("compacted gaps count=%d interval=%d..%d", count, started, ended)
	}
}
