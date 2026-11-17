package bootstrap

import (
	"context"
	"path/filepath"
	"testing"

	"netdock/internal/database"
	"netdock/internal/secret"
	"netdock/internal/user"
)

func TestEffectiveDesiredProviderMarksControlSnapshotsPortable(t *testing.T) {
	db, err := database.Open(database.Config{Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO nodes(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms) VALUES('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0)`); err != nil {
		t.Fatal(err)
	}
	cipher, err := secret.NewCipher(make([]byte, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatal(err)
	}
	repo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: make([]byte, 32)})
	provider := effectiveDesiredProvider{users: repo, portable: true}
	state, err := provider.Desired(context.Background(), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if !state.Config.Portable {
		t.Fatal("control effective configuration must use portable TLS references")
	}
}
