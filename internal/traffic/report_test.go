package traffic_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"netdock/internal/database"
	"netdock/internal/traffic"
)

func reportDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	seedReportData(t, db)
	return db
}

func seedReportData(t *testing.T, db *sql.DB) {
	t.Helper()
	statements := []string{
		`INSERT INTO nodes (id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms)
		 VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`,
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('ib-1','node-1','trojan-tls','trojan',1,'0.0.0.0',8443,'{}','{}',0,0)`,
		`INSERT INTO users (id,display_name,status,created_at_ms,updated_at_ms)
		 VALUES ('user-1','Alice','ACTIVE',0,0), ('user-2','=BOB()','ACTIVE',0,0)`,
		`INSERT INTO user_credentials (id,user_id,inbound_id,protocol,runtime_key,secret_ciphertext,secret_nonce,key_version,desired_present,sync_state,generation,created_at_ms,updated_at_ms)
		 VALUES ('cred-1','user-1','ib-1','trojan','nd:c1',x'00',x'00',1,1,'IN_SYNC',1,0,0),
		        ('cred-2','user-2','ib-1','trojan','nd:c2',x'00',x'00',1,1,'IN_SYNC',1,0,0)`,
		`INSERT INTO core_epochs (id,node_id,pid,process_started_ms,reason,integrity_status,anomaly_reason,opened_at_ms,last_sampled_at_ms,closed_at_ms)
		 VALUES ('epoch-1','node-1',10,0,'START','COMPLETE',NULL,500000,2900000,3000000),
		        ('epoch-2','node-1',11,0,'START','INCOMPLETE','UNGRACEFUL_EXIT',3000000,3500000,NULL)`,
		`INSERT INTO traffic_gaps (id,node_id,core_epoch_id,runtime_key,reason,started_at_ms,ended_at_ms,last_known_counter,details_json,created_at_ms)
		 VALUES ('gap-1','node-1','epoch-2',NULL,'UNGRACEFUL_EXIT',3400000,NULL,100,'{}',3400000)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	ledger := []struct {
		id, user, cred, direction string
		at, delta                 int64
	}{
		{"l1", "user-1", "cred-1", "UPLINK", 1000000, 100},
		{"l2", "user-1", "cred-1", "DOWNLINK", 1000000, 200},
		{"l3", "user-2", "cred-2", "UPLINK", 1100000, 300},
		{"l4", "user-2", "cred-2", "DOWNLINK", 1100000, 400},
		{"l5", "user-1", "cred-1", "UPLINK", 2000000, 50},
		{"l6", "user-2", "cred-2", "DOWNLINK", 2500000, 700},
		{"l7", "user-1", "cred-1", "UPLINK", 4000000, 999}, // outside range
	}
	for index, entry := range ledger {
		if _, err := db.Exec(`INSERT INTO usage_ledger
			(id,node_id,user_id,credential_id,core_epoch_id,direction,delta_bytes,counter_before,counter_after,observed_at_ms,idempotency_key,source)
			VALUES (?, 'node-1', ?, ?, 'epoch-1', ?, ?, 0, ?, ?, ?, 'XRAY_STATS')`,
			entry.id, entry.user, entry.cred, entry.direction, entry.delta, entry.delta,
			entry.at, "idem-"+string(rune('a'+index))); err != nil {
			t.Fatalf("insert ledger %d: %v", index, err)
		}
	}
}

func TestTrafficSeriesSumsOnlyLedgeredBytesAndDisclosesIntegrity(t *testing.T) {
	db := reportDB(t)
	repo := traffic.NewRepository(db)
	report, err := repo.Series(context.Background(), traffic.SeriesQuery{
		NodeID: "node-1", SinceMs: 900000, UntilMs: 3500000, BucketMs: 1000000,
	})
	if err != nil {
		t.Fatalf("Series: %v", err)
	}
	if len(report.Points) != 2 {
		t.Fatalf("points = %+v", report.Points)
	}
	first := report.Points[0]
	if first.BucketStartMs != 1000000 || first.UplinkBytes != 400 || first.DownlinkBytes != 600 {
		t.Fatalf("first point = %+v", first)
	}
	second := report.Points[1]
	if second.BucketStartMs != 2000000 || second.UplinkBytes != 50 || second.DownlinkBytes != 700 {
		t.Fatalf("second point = %+v", second)
	}
	var total int64
	for _, point := range report.Points {
		total += point.UplinkBytes + point.DownlinkBytes
	}
	if total != 1750 {
		t.Fatalf("series total = %d, want exactly the ledgered 1750 bytes", total)
	}
	if report.Integrity != "INCOMPLETE" || len(report.Epochs) != 2 || len(report.Gaps) != 1 {
		t.Fatalf("integrity/epochs/gaps = %s/%d/%d", report.Integrity, len(report.Epochs), len(report.Gaps))
	}
	if report.Gaps[0].Reason != "UNGRACEFUL_EXIT" || report.Gaps[0].EndedAtMs != nil {
		t.Fatalf("gap = %+v", report.Gaps[0])
	}
}

func TestTrafficRankingOrdersObservedBytesOnly(t *testing.T) {
	db := reportDB(t)
	repo := traffic.NewRepository(db)
	report, err := repo.Ranking(context.Background(), traffic.RankingQuery{
		NodeID: "node-1", SinceMs: 900000, UntilMs: 3500000, Limit: 10,
	})
	if err != nil {
		t.Fatalf("Ranking: %v", err)
	}
	if len(report.Entries) != 2 {
		t.Fatalf("entries = %+v", report.Entries)
	}
	if report.Entries[0].UserID != "user-2" || report.Entries[0].TotalBytes != 1400 ||
		report.Entries[0].DisplayName != "=BOB()" {
		t.Fatalf("first entry = %+v", report.Entries[0])
	}
	if report.Entries[1].UserID != "user-1" || report.Entries[1].TotalBytes != 350 {
		t.Fatalf("second entry = %+v", report.Entries[1])
	}
	if report.Integrity != "INCOMPLETE" || len(report.Gaps) != 1 {
		t.Fatalf("integrity/gaps = %s/%d", report.Integrity, len(report.Gaps))
	}
}

func TestTrafficReportsRejectUnboundedQueries(t *testing.T) {
	db := reportDB(t)
	repo := traffic.NewRepository(db)
	ctx := context.Background()
	seriesCases := []traffic.SeriesQuery{
		{NodeID: "node-1"},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: 1000},
		{NodeID: "node-1", SinceMs: 0, UntilMs: 1000},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: traffic.MaxReportSpanMs + 2000},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: 5000, BucketMs: 1},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: 5000, BucketMs: traffic.MaxReportSpanMs},
		{SinceMs: 1000, UntilMs: 5000},
	}
	for index, query := range seriesCases {
		if _, err := repo.Series(ctx, query); !errors.Is(err, traffic.ErrInvalidReportQuery) {
			t.Fatalf("series case %d error = %v, want ErrInvalidReportQuery", index, err)
		}
	}
	rankingCases := []traffic.RankingQuery{
		{NodeID: "node-1"},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: 2000, Limit: 101},
		{NodeID: "node-1", SinceMs: 1000, UntilMs: 2000, Limit: -1},
		{NodeID: "node-1", SinceMs: 0, UntilMs: 2000},
	}
	for index, query := range rankingCases {
		if _, err := repo.Ranking(ctx, query); !errors.Is(err, traffic.ErrInvalidReportQuery) {
			t.Fatalf("ranking case %d error = %v, want ErrInvalidReportQuery", index, err)
		}
	}
}

func TestTrafficReportCapsBucketsAndLists(t *testing.T) {
	db := reportDB(t)
	repo := traffic.NewRepository(db)
	if _, err := repo.Series(context.Background(), traffic.SeriesQuery{
		NodeID: "node-1", SinceMs: 1, UntilMs: 1 + traffic.MaxReportBuckets*60000 + 1, BucketMs: 60000,
	}); !errors.Is(err, traffic.ErrInvalidReportQuery) {
		t.Fatalf("too many buckets error = %v, want ErrInvalidReportQuery", err)
	}
}
