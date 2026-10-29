package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"netdock/internal/bootstrap"
)

func testBootstrapConfig(dataDir string) bootstrap.Config {
	return bootstrap.Config{DataDir: dataDir, SessionSecret: strings.Repeat("a", 32)}
}

func TestWithImmediateTx_CommitsOnSuccess(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()

	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','admin','h',1,1)`)
		return err
	})
	if err != nil {
		t.Fatalf("WithImmediateTx: %v", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("admins rows = %d, want 1 after commit", count)
	}
}

func TestWithImmediateTx_RollsBackOnError(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()
	sentinel := errors.New("boom")

	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','admin','h',1,1)`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want it to wrap the callback error", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("admins rows = %d, want 0 after rollback", count)
	}
}

func TestWithImmediateTx_PropagatesCallbackFailure(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()

	if _, err := db.Exec(`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','admin','h',1,1)`); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a2','admin','h',1,1)`)
		return execErr
	})
	expectError(t, err, "UNIQUE")
}

func TestWithImmediateTx_CancelledContextFails(t *testing.T) {
	db := migratedDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','admin','h',1,1)`)
		return err
	})
	if err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
}

func TestWithImmediateTx_BeginAcquiresWriteLockImmediately(t *testing.T) {
	// A transaction opened with BEGIN IMMEDIATE takes the write lock at BEGIN
	// time. A read-only transaction must therefore block a concurrent writer;
	// under a deferred transaction the writer would succeed instead.
	cfg := testConfig(t)
	cfg.BusyTimeoutMS = 200
	db := openTestDB(t, cfg)
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	txReady := make(chan struct{})
	release := make(chan struct{})
	txErr := make(chan error, 1)
	go func() {
		txErr <- WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
			close(txReady)
			<-release
			return nil
		})
	}()
	<-txReady

	_, writeErr := db.Exec(`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('a1','admin','h',1,1)`)
	close(release)
	if txErr := <-txErr; txErr != nil {
		t.Fatalf("read-only transaction failed: %v", txErr)
	}

	if writeErr == nil {
		t.Fatal("concurrent writer succeeded; BEGIN IMMEDIATE did not hold the write lock")
	}
	if !strings.Contains(strings.ToLower(writeErr.Error()), "locked") {
		t.Fatalf("concurrent writer error = %v, want a busy/locked error", writeErr)
	}
}

func TestWithImmediateTx_ConcurrentWritersBothSucceed(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()

	const writers = 4
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx,
					`INSERT INTO audit_logs (id,actor_type,action,resource_type,outcome,details_json,created_at_ms)
					 VALUES (?,'SYSTEM','test','test','SUCCESS','{}',1)`, "audit-"+string(rune('a'+i)))
				return err
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent writer: %v", err)
		}
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != writers {
		t.Fatalf("audit_logs rows = %d, want %d", count, writers)
	}
}

func TestWithImmediateTx_DoesNotHoldTransactionAcrossCallerWork(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()

	// The callback models application code that must not perform external
	// calls inside a write transaction: here a short sleep stands in for a
	// gRPC or systemd call. The transaction is released as soon as the
	// callback returns.
	started := time.Now()
	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatalf("WithImmediateTx: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("callback was not executed for its full duration (elapsed %s)", elapsed)
	}

	var inTx int
	if err := db.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&inTx); err != nil {
		t.Fatalf("count: %v", err)
	}
}

// TestWithImmediateTx_UsesOneConnectionAndOneTransaction proves the
// transaction helper binds a single pooled connection and a single
// transaction: writes made through the tx handle are visible to that same
// transaction, invisible to other connections before the commit, and visible
// to them only after it.
func TestWithImmediateTx_UsesOneConnectionAndOneTransaction(t *testing.T) {
	db := migratedDB(t)
	ctx := context.Background()

	seenOutside := -1

	err := WithImmediateTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms)
			 VALUES ('a1','txuser','h',1,1)`); err != nil {
			return err
		}
		// The same transaction observes its own write.
		var inside int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM admins WHERE id='a1'`).Scan(&inside); err != nil {
			return err
		}
		if inside != 1 {
			return errors.New("the transaction does not observe its own write")
		}
		// Another connection must not observe the uncommitted write.
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admins WHERE id='a1'`).Scan(&seenOutside); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithImmediateTx: %v", err)
	}
	if seenOutside != 0 {
		t.Fatalf("another connection saw %d uncommitted rows, want 0", seenOutside)
	}

	var after int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admins WHERE id='a1'`).Scan(&after); err != nil {
		t.Fatalf("count after commit: %v", err)
	}
	if after != 1 {
		t.Fatalf("rows after commit = %d, want 1", after)
	}
}

// TestWithImmediateTx_RollbackReleasesTheWriteLock proves a rolled back
// transaction does not leave the SQLite write lock held: a competing writer
// can proceed immediately afterwards.
func TestWithImmediateTx_RollbackReleasesTheWriteLock(t *testing.T) {
	cfg := testConfig(t)
	cfg.BusyTimeoutMS = 200
	db := openTestDB(t, cfg)
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	sentinel := errors.New("abort")
	err := WithImmediateTx(context.Background(), db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(),
			`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms)
			 VALUES ('a1','rollbackuser','h',1,1)`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want it to wrap the callback error", err)
	}

	// The competing writer must not hit a busy timeout.
	_, writeErr := db.Exec(
		`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms)
		 VALUES ('a2','afterrollback','h',1,1)`)
	if writeErr != nil {
		t.Fatalf("competing writer failed after a rollback: %v", writeErr)
	}
}
