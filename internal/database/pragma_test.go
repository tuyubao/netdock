package database

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pragmaInt(t *testing.T, db *sql.DB, pragma string) int {
	t.Helper()
	var v int
	if err := db.QueryRow("PRAGMA " + pragma).Scan(&v); err != nil {
		t.Fatalf("query %s: %v", pragma, err)
	}
	return v
}

func pragmaString(t *testing.T, db *sql.DB, pragma string) string {
	t.Helper()
	var v string
	if err := db.QueryRow("PRAGMA " + pragma).Scan(&v); err != nil {
		t.Fatalf("query %s: %v", pragma, err)
	}
	return v
}

func TestOpen_AppliesRequiredPragmas(t *testing.T) {
	cfg := testConfig(t)
	db := openTestDB(t, cfg)

	if got := pragmaInt(t, db, "foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
	if got := strings.ToLower(pragmaString(t, db, "journal_mode")); got != "wal" {
		t.Errorf("journal_mode = %q, want wal", got)
	}
	// SQLite reports synchronous: 0=OFF, 1=NORMAL, 2=FULL.
	if got := pragmaInt(t, db, "synchronous"); got != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", got)
	}
	if got := pragmaInt(t, db, "busy_timeout"); got != cfg.BusyTimeoutMS {
		t.Errorf("busy_timeout = %d, want %d", got, cfg.BusyTimeoutMS)
	}
}

func TestOpen_PragmasAreEffectiveOnEveryConnection(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxOpenConns = 3
	cfg.MaxIdleConns = 3
	db := openTestDB(t, cfg)

	conns := make([]*sql.Conn, 0, cfg.MaxOpenConns)
	for i := 0; i < cfg.MaxOpenConns; i++ {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatalf("acquire connection %d: %v", i, err)
		}
		conns = append(conns, conn)
	}
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	for i, conn := range conns {
		var fk int
		if err := conn.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("connection %d foreign_keys: %v", i, err)
		}
		if fk != 1 {
			t.Errorf("connection %d foreign_keys = %d, want 1", i, fk)
		}
		var sync int
		if err := conn.QueryRowContext(context.Background(), "PRAGMA synchronous").Scan(&sync); err != nil {
			t.Fatalf("connection %d synchronous: %v", i, err)
		}
		if sync != 2 {
			t.Errorf("connection %d synchronous = %d, want 2 (FULL)", i, sync)
		}
		var busy int
		if err := conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatalf("connection %d busy_timeout: %v", i, err)
		}
		if busy != cfg.BusyTimeoutMS {
			t.Errorf("connection %d busy_timeout = %d, want %d", i, busy, cfg.BusyTimeoutMS)
		}
	}
}

// TestOpen_ForeignKeysAreActuallyEnforced proves the pragma is not merely
// set but effective: an orphan row must be rejected. The comparison case
// opens the same file with a driver DSN that omits the pragma and shows the
// row would otherwise be accepted.
func TestOpen_ForeignKeysAreActuallyEnforced(t *testing.T) {
	cfg := testConfig(t)
	db := openTestDB(t, cfg)
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	_, err := db.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i1','missing-node','t','trojan',1,'0.0.0.0',443,'{}','{}',1,1)`)
	expectError(t, err, "FOREIGN KEY")

	// Control: the same schema without the foreign_keys pragma accepts it.
	control, err := sql.Open("sqlite3", "file:"+cfg.Path)
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	defer control.Close()
	if _, err := control.Exec(
		`INSERT INTO inbounds (id,node_id,tag,protocol,enabled,listen_address,listen_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		 VALUES ('i2','missing-node','t','trojan',1,'0.0.0.0',444,'{}','{}',1,1)`); err != nil {
		t.Fatalf("control insert must succeed to prove the pragma is what enforces it: %v", err)
	}
}

func TestOpen_RespectsConnectionPoolLimits(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxOpenConns = 2
	cfg.MaxIdleConns = 2
	db := openTestDB(t, cfg)

	ctx := context.Background()
	held := make([]*sql.Conn, 0, 2)
	for i := 0; i < 2; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d: %v", i, err)
		}
		held = append(held, conn)
	}

	// The pool is exhausted; a third acquisition must block and time out.
	shortCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	third, err := db.Conn(shortCtx)
	if err == nil {
		_ = third.Close()
		t.Fatal("expected the pool to block the third connection, got none")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third connection error = %v, want context deadline exceeded", err)
	}

	// Releasing one connection frees a slot.
	_ = held[0].Close()
	freeCtx, freeCancel := context.WithTimeout(ctx, 2*time.Second)
	defer freeCancel()
	reacquired, err := db.Conn(freeCtx)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	_ = reacquired.Close()
	_ = held[1].Close()
}

func TestOpen_ReusesIdleConnections(t *testing.T) {
	cfg := testConfig(t)
	cfg.MaxOpenConns = 2
	cfg.MaxIdleConns = 2
	db := openTestDB(t, cfg)

	for i := 0; i < 5; i++ {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		_ = conn.Close()
	}
	stats := db.Stats()
	if stats.MaxOpenConnections != 2 {
		t.Errorf("MaxOpenConnections = %d, want 2", stats.MaxOpenConnections)
	}
	if stats.OpenConnections > 2 {
		t.Errorf("OpenConnections = %d, want <= 2", stats.OpenConnections)
	}
	if stats.Idle > 2 {
		t.Errorf("Idle = %d, want <= 2", stats.Idle)
	}
}

func TestOpen_CreatesParentDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "netdock")
	cfg := testConfig(t)
	cfg.Path = filepath.Join(dir, "netdock.db")
	db := openTestDB(t, cfg)
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER)`); err != nil {
		t.Fatalf("db not usable: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
}

func TestOpen_FailsWhenDataDirCannotBeCreated(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	cfg := testConfig(t)
	cfg.Path = filepath.Join(blocker, "netdock.db")
	if _, err := Open(cfg); err == nil {
		t.Fatal("expected an error when the data directory cannot be created")
	}
}

func TestOpen_FailsWithoutPath(t *testing.T) {
	if _, err := Open(Config{}); err == nil {
		t.Fatal("expected an error for an empty path")
	}
}

func TestOpen_DefaultBusyTimeoutApplied(t *testing.T) {
	cfg := testConfig(t)
	cfg.BusyTimeoutMS = 0 // unset: the default must apply
	db := openTestDB(t, cfg)
	if got := pragmaInt(t, db, "busy_timeout"); got != DefaultBusyTimeoutMS {
		t.Errorf("busy_timeout = %d, want default %d", got, DefaultBusyTimeoutMS)
	}
}

func TestOpen_DSNCarriesRequiredPragmas(t *testing.T) {
	cfg := testConfig(t)
	dsn := buildDSN(cfg)
	for _, want := range []string{
		"_foreign_keys=on",
		"_journal_mode=WAL",
		"_synchronous=FULL",
		"_txlock=immediate",
		"_busy_timeout=5000",
	} {
		if !strings.Contains(dsn, want) {
			t.Errorf("DSN %q does not contain %q", dsn, want)
		}
	}
}

func TestConfigFromBootstrap_UsesDatabasePath(t *testing.T) {
	cfg := ConfigFromBootstrap(testBootstrapConfig("/var/lib/netdock"))
	if cfg.Path != "/var/lib/netdock/netdock.db" {
		t.Errorf("Path = %q, want /var/lib/netdock/netdock.db", cfg.Path)
	}
	if cfg.BusyTimeoutMS != DefaultBusyTimeoutMS {
		t.Errorf("BusyTimeoutMS = %d, want %d", cfg.BusyTimeoutMS, DefaultBusyTimeoutMS)
	}
	if cfg.MaxOpenConns <= 0 {
		t.Errorf("MaxOpenConns = %d, want a positive pool limit", cfg.MaxOpenConns)
	}
}
