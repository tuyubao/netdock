package database

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"netdock/migrations"
)

// TestAdminRolesMigrationPromotesExistingAdministrators applies migrations
// 0001-0005, inserts a pre-role administrator, then applies 0006 and proves
// the existing row becomes OWNER without touching its password hash.
func TestAdminRolesMigrationPromotesExistingAdministrators(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t, testConfig(t))

	prefix := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "0006_admin_roles.sql" {
			continue
		}
		content, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		prefix[name] = &fstest.MapFile{Data: content}
	}
	if err := migrateFromFS(ctx, db, prefix); err != nil {
		t.Fatalf("migrate prefix: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO admins
		(id, username, password_hash, created_at_ms, updated_at_ms)
		VALUES ('admin-legacy','owner','legacy-hash',1,1)`); err != nil {
		t.Fatalf("insert legacy admin: %v", err)
	}
	roleMigration, err := fs.ReadFile(migrations.FS, "0006_admin_roles.sql")
	if err != nil {
		t.Fatalf("read 0006: %v", err)
	}
	if err := migrateFromFS(ctx, db, fstest.MapFS{
		"0006_admin_roles.sql": &fstest.MapFile{Data: roleMigration},
	}); err != nil {
		t.Fatalf("migrate 0006: %v", err)
	}
	var role, hash string
	if err := db.QueryRow(`SELECT role, password_hash FROM admins WHERE id='admin-legacy'`).Scan(&role, &hash); err != nil {
		t.Fatalf("read legacy admin: %v", err)
	}
	if role != "OWNER" || hash != "legacy-hash" {
		t.Fatalf("legacy admin role/hash = %s/%s, want OWNER/legacy-hash", role, hash)
	}
}
