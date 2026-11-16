package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestUnifiedUsersMigrationCopiesAdministratorsAndEnforcesSingleOwner(t *testing.T) {
	db, err := Open(Config{Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 1, MaxIdleConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := ensureMigrationsTable(ctx, db); err != nil {
		t.Fatal(err)
	}
	all, err := loadMigrations(embeddedMigrations())
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migration.Version >= 17 {
			break
		}
		if err := applyMigration(ctx, db, migration); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO admins (id,username,password_hash,role,created_at_ms,updated_at_ms) VALUES ('admin-1','admin','hash','OWNER',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	var username, role string
	var enabled int
	if err := db.QueryRow(`SELECT username, role, login_enabled FROM users WHERE role='OWNER'`).Scan(&username, &role, &enabled); err != nil {
		if err == sql.ErrNoRows {
			t.Fatal("migration did not create the owner account")
		}
		t.Fatal(err)
	}
	if role != "OWNER" || enabled != 1 || username == "" {
		t.Fatalf("owner = %q %q %d", username, role, enabled)
	}
	if _, err := db.Exec(`INSERT INTO users (id,display_name,status,username,password_hash,role,login_enabled,created_at_ms,updated_at_ms) VALUES ('owner-2','owner-2','ACTIVE','owner-2','x','OWNER',1,1,1)`); err == nil {
		t.Fatal("a second active OWNER was accepted")
	}
}

func TestUnifiedUsersMigrationAddsPortalContentTables(t *testing.T) {
	db := migratedDB(t)
	if _, err := db.Exec(`INSERT INTO announcements (id,title,body,enabled,created_at_ms,updated_at_ms) VALUES ('n1','维护','今晚维护',1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO client_downloads (id,name,platform,url,subscription_format,enabled,sort_order,created_at_ms,updated_at_ms) VALUES ('c1','Clash Verge','Windows','https://example.com','clash',1,10,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO client_downloads (id,name,platform,url,subscription_format,enabled,sort_order,created_at_ms,updated_at_ms) VALUES ('c2','bad','Windows','http://example.com','clash',1,20,1,1)`); err == nil {
		t.Fatal("non-HTTPS client URL was accepted")
	}
}
