package config

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(database.Config{
		Path:          dir + "/netdock.db",
		MaxOpenConns:  4,
		MaxIdleConns:  4,
		BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("database.Migrate: %v", err)
	}
	return db
}

func insertNode(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO nodes
		(id, name, core_type, grpc_endpoint, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, 'xray', '127.0.0.1:10085', 'STOPPED', 0, 0)`, id, id)
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
}

func newStore(t *testing.T, db *sql.DB) *Store {
	t.Helper()
	store, err := NewStore(StoreConfig{DB: db, Dir: filepath.Join(t.TempDir(), "config")})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

func newLease(t *testing.T, db *sql.DB, nodeID string) *coordination.Lease {
	t.Helper()
	coord := coordination.NewCoordinator(db)
	lease, err := coord.Acquire(context.Background(), nodeID, coordination.OwnerCheckpoint, "cp-1", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	return lease
}

func recoverContent(t *testing.T) []byte {
	t.Helper()
	return []byte("{\n  \"recovery\": \"test\"\n}\n")
}

func prepare(t *testing.T, store *Store, generation int64) *PreparedRevision {
	t.Helper()
	prepared, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID:     "node-1",
		Generation: generation,
		Kind:       KindRecovery,
		Content:    recoverContent(t),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return prepared
}

func setGeneration(t *testing.T, db *sql.DB, nodeID string, generation int64) {
	t.Helper()
	if _, err := db.Exec(`UPDATE nodes SET desired_generation = ? WHERE id = ?`, generation, nodeID); err != nil {
		t.Fatalf("set generation: %v", err)
	}
}

func TestPrepareWritesA0600FileWithTheDigestOfTheContent(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)

	prepared, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID:     "node-1",
		Generation: 1,
		Kind:       KindRecovery,
		Content:    recoverContent(t),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	info, err := os.Stat(prepared.TempPath)
	if err != nil {
		t.Fatalf("stat temp file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("temp mode = %o, want 600", info.Mode().Perm())
	}
	content, err := os.ReadFile(prepared.TempPath)
	if err != nil {
		t.Fatalf("read temp file: %v", err)
	}
	if string(content) != string(recoverContent(t)) {
		t.Fatal("the temp file does not hold the prepared content")
	}
	if len(prepared.SHA256) != 64 {
		t.Fatalf("SHA256 = %q, want a hex sha256", prepared.SHA256)
	}
	if !strings.Contains(prepared.FinalPath, "recovery.g1.") {
		t.Fatalf("FinalPath = %q, want a generation manifest in the name", prepared.FinalPath)
	}
}

func TestPrepareRejectsInvalidArguments(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)

	cases := []struct {
		name string
		req  PrepareRequest
	}{
		{"empty node", PrepareRequest{Generation: 1, Kind: KindRecovery, Content: []byte("{}")}},
		{"negative generation", PrepareRequest{NodeID: "node-1", Generation: -1, Kind: KindRecovery, Content: []byte("{}")}},
		{"empty kind", PrepareRequest{NodeID: "node-1", Generation: 1, Content: []byte("{}")}},
		{"unknown kind", PrepareRequest{NodeID: "node-1", Generation: 1, Kind: "X", Content: []byte("{}")}},
		{"empty content", PrepareRequest{NodeID: "node-1", Generation: 1, Kind: KindRecovery}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Prepare(context.Background(), tc.req); !errors.Is(err, core.ErrInvalidArgument) {
				t.Fatalf("Prepare error = %v, want %v", err, core.ErrInvalidArgument)
			}
		})
	}
}

func TestActivatePersistsAnActiveRevision(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)

	revision, err := store.Activate(context.Background(), lease, prepared)
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if revision.ID == "" {
		t.Fatal("the revision has no id")
	}
	if revision.Kind != KindRecovery || revision.State != StateActive {
		t.Fatalf("revision = %+v, want an ACTIVE RECOVERY revision", revision)
	}
	if revision.ContentSHA256 != prepared.SHA256 {
		t.Fatalf("recorded hash %q, want %q", revision.ContentSHA256, prepared.SHA256)
	}

	if _, err := os.Stat(prepared.TempPath); !os.IsNotExist(err) {
		t.Fatalf("the temp file still exists after activation (err %v)", err)
	}
	content, err := os.ReadFile(prepared.FinalPath)
	if err != nil {
		t.Fatalf("the published file is missing: %v", err)
	}
	if string(content) != string(recoverContent(t)) {
		t.Fatal("the published file does not hold the candidate content")
	}
	info, err := os.Stat(prepared.FinalPath)
	if err != nil {
		t.Fatalf("stat published file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("published mode = %o, want 600", info.Mode().Perm())
	}

	var (
		generation int64
		kind       string
		state      string
		path       string
	)
	if err := db.QueryRow(`SELECT generation, kind, state, content_path
		FROM config_revisions WHERE id = ?`, revision.ID).Scan(&generation, &kind, &state, &path); err != nil {
		t.Fatalf("read revision row: %v", err)
	}
	if generation != 1 || kind != "RECOVERY" || state != "ACTIVE" {
		t.Fatalf("row = %d/%s/%s, want 1/RECOVERY/ACTIVE", generation, kind, state)
	}
	if path != prepared.FinalPath {
		t.Fatalf("row content_path = %q, want %q", path, prepared.FinalPath)
	}
}

func TestActivateSupersedesThePreviousRecoveryRevision(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)

	first, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("first Activate: %v", err)
	}
	setGeneration(t, db, "node-1", 2)
	second, err := store.Activate(context.Background(), lease, prepare(t, store, 2))
	if err != nil {
		t.Fatalf("second Activate: %v", err)
	}

	var firstState string
	if err := db.QueryRow(`SELECT state FROM config_revisions WHERE id = ?`, first.ID).Scan(&firstState); err != nil {
		t.Fatalf("read first revision: %v", err)
	}
	if firstState != "SUPERSEDED" {
		t.Fatalf("previous revision state = %q, want SUPERSEDED", firstState)
	}
	var secondState string
	if err := db.QueryRow(`SELECT state FROM config_revisions WHERE id = ?`, second.ID).Scan(&secondState); err != nil {
		t.Fatalf("read second revision: %v", err)
	}
	if secondState != "ACTIVE" {
		t.Fatalf("new revision state = %q, want ACTIVE", secondState)
	}
}

func TestActivateRejectsAStaleLease(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	stale := newLease(t, db, "node-1")
	prepared := prepare(t, store, 1)

	// Expire the lease through the database clock, then take over.
	if _, err := db.Exec(`UPDATE node_mutation_leases
		SET acquired_at_ms = acquired_at_ms - 600000,
		    lease_expires_at_ms = lease_expires_at_ms - 600000
		WHERE node_id = 'node-1'`); err != nil {
		t.Fatalf("backdate lease: %v", err)
	}
	coord := coordination.NewCoordinator(db)
	if _, err := coord.Acquire(context.Background(), "node-1", coordination.OwnerCheckpoint, "cp-2", time.Minute); err != nil {
		t.Fatalf("takeover Acquire: %v", err)
	}

	_, err := store.Activate(context.Background(), stale, prepared)
	if !errors.Is(err, coordination.ErrLeaseLost) {
		t.Fatalf("Activate error = %v, want %v", err, coordination.ErrLeaseLost)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d revisions were persisted by a stale lease", count)
	}
	if _, err := os.Stat(prepared.FinalPath); !os.IsNotExist(err) {
		t.Fatalf("a stale lease published the file (err %v)", err)
	}
}

func TestActivateRejectsAStaleGeneration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	prepared := prepare(t, store, 1)

	setGeneration(t, db, "node-1", 2)

	_, err := store.Activate(context.Background(), lease, prepared)
	if !errors.Is(err, coordination.ErrGenerationChanged) {
		t.Fatalf("Activate error = %v, want %v", err, coordination.ErrGenerationChanged)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d revisions were persisted for a stale generation", count)
	}
}

func TestActivateIsIdempotentForTheSameGeneration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)

	first, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("first Activate: %v", err)
	}
	second, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("second Activate: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("idempotent activation created a new revision %q (first %q)", second.ID, first.ID)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 1 {
		t.Fatalf("%d revisions for one generation, want 1", count)
	}
}

func TestActivateRejectsDifferentContentForTheSameGeneration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)

	if _, err := store.Activate(context.Background(), lease, prepare(t, store, 1)); err != nil {
		t.Fatalf("first Activate: %v", err)
	}

	conflicting, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID:     "node-1",
		Generation: 1,
		Kind:       KindRecovery,
		Content:    []byte("{\"different\":true}\n"),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	_, err = store.Activate(context.Background(), lease, conflicting)
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("Activate error = %v, want %v", err, ErrRevisionConflict)
	}
}

func TestInspectReportsEmptyBeforeTheFirstCheckpoint(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectEmpty {
		t.Fatalf("Status = %q, want %q", inspection.Status, InspectEmpty)
	}
}

func TestInspectReportsConsistentAfterActivate(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	revision, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectConsistent {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectConsistent, inspection.Detail)
	}
	if inspection.Active == nil || inspection.Active.ID != revision.ID {
		t.Fatalf("Active = %+v, want revision %q", inspection.Active, revision.ID)
	}
}

func TestInspectReportsAdoptableAfterRenameWithoutDatabaseCommit(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	prepared := prepare(t, store, 1)

	// Simulate a crash between the atomic rename and the revision commit.
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		t.Fatalf("simulate rename: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectAdoptable {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectAdoptable, inspection.Detail)
	}
	if inspection.Candidate == nil || inspection.Candidate.Generation != 1 {
		t.Fatalf("Candidate = %+v, want generation 1", inspection.Candidate)
	}
	if inspection.Candidate.SHA256 != prepared.SHA256 {
		t.Fatalf("Candidate hash = %q, want %q", inspection.Candidate.SHA256, prepared.SHA256)
	}
}

func TestInspectReportsConflictWhenThePublishedFileIsTamperedWith(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	revision, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}

	if err := os.WriteFile(revision.ContentPath, []byte("{\"tampered\":true}\n"), 0o600); err != nil {
		t.Fatalf("tamper with the file: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectConflict {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectConflict, inspection.Detail)
	}
}

func TestInspectReportsConflictWhenTheRevisionFileIsMissing(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	revision, err := store.Activate(context.Background(), lease, prepare(t, store, 1))
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if err := os.Remove(revision.ContentPath); err != nil {
		t.Fatalf("remove revision file: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectConflict {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectConflict, inspection.Detail)
	}
}

func TestInspectReportsConflictForAnUnparsableRecoveryFile(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)

	nodeDir := filepath.Join(store.dir, "node-1")
	if err := os.MkdirAll(nodeDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "recovery.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write unexpected file: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectConflict {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectConflict, inspection.Detail)
	}
}

func TestAdoptRecordsTheCandidateRevision(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		t.Fatalf("simulate rename: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	revision, err := store.Adopt(context.Background(), lease, *inspection.Candidate)
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if revision.Generation != 1 || revision.State != StateActive {
		t.Fatalf("adopted revision = %+v, want generation 1 ACTIVE", revision)
	}
	if revision.ContentSHA256 != prepared.SHA256 {
		t.Fatalf("adopted hash = %q, want %q", revision.ContentSHA256, prepared.SHA256)
	}

	after, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect after Adopt: %v", err)
	}
	if after.Status != InspectConsistent {
		t.Fatalf("Status after Adopt = %q, want %q (detail %q)", after.Status, InspectConsistent, after.Detail)
	}
}

func TestAdoptRejectsAStaleGeneration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	prepared := prepare(t, store, 1)
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		t.Fatalf("simulate rename: %v", err)
	}
	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}

	setGeneration(t, db, "node-1", 2)

	if _, err := store.Adopt(context.Background(), lease, *inspection.Candidate); !errors.Is(err, coordination.ErrGenerationChanged) {
		t.Fatalf("Adopt error = %v, want %v", err, coordination.ErrGenerationChanged)
	}
}

func TestActivateRollsBackTheDatabaseOnACommitFailure(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)

	t.Cleanup(func() { store.testHookBeforeCommit = nil })
	store.testHookBeforeCommit = func() error { return errors.New("injected commit failure") }

	_, err := store.Activate(context.Background(), lease, prepared)
	if err == nil {
		t.Fatal("Activate succeeded despite the injected commit failure")
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d revisions survived the failed transaction, want 0", count)
	}
	// The rename happened before the commit, so recovery must classify the
	// orphaned file as adoptable rather than losing it.
	if _, err := os.Stat(prepared.FinalPath); err != nil {
		t.Fatalf("the published file is missing after the failed commit: %v", err)
	}
	store.testHookBeforeCommit = nil
	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspection.Status != InspectAdoptable {
		t.Fatalf("Status = %q, want %q (detail %q)", inspection.Status, InspectAdoptable, inspection.Detail)
	}
}

func TestActivateRefusesACandidateThatChangedAfterPrepare(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)

	if err := os.WriteFile(prepared.TempPath, []byte("{\"tampered\":true}\n"), 0o600); err != nil {
		t.Fatalf("tamper with the candidate: %v", err)
	}

	if _, err := store.Activate(context.Background(), lease, prepared); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Activate error = %v, want %v", err, core.ErrUnavailable)
	}
	if _, err := os.Stat(prepared.FinalPath); !os.IsNotExist(err) {
		t.Fatalf("a tampered candidate was published (err %v)", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d revisions were persisted for a tampered candidate", count)
	}
}

func TestStoreRejectsNodeIDsThatAreNotASingleSegment(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")

	for _, nodeID := range []string{"..", "../escape", "a/b", `a\b`} {
		if _, err := store.Prepare(context.Background(), PrepareRequest{
			NodeID: nodeID, Generation: 0, Kind: KindRecovery, Content: recoverContent(t),
		}); !errors.Is(err, core.ErrInvalidArgument) {
			t.Fatalf("Prepare(%q) error = %v, want %v", nodeID, err, core.ErrInvalidArgument)
		}
		if _, err := store.Inspect(context.Background(), nodeID); !errors.Is(err, core.ErrInvalidArgument) {
			t.Fatalf("Inspect(%q) error = %v, want %v", nodeID, err, core.ErrInvalidArgument)
		}
	}

	prepared := prepare(t, store, 0)
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		t.Fatalf("simulate rename: %v", err)
	}
	candidate := CandidateFile{
		NodeID:     "../escape",
		Generation: 0,
		Kind:       KindRecovery,
		Path:       prepared.FinalPath,
		SHA256:     prepared.SHA256,
	}
	if _, err := store.Adopt(context.Background(), lease, candidate); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("Adopt error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

func TestNewStoreRejectsInvalidConfigs(t *testing.T) {
	db := testDB(t)
	if _, err := NewStore(StoreConfig{Dir: t.TempDir()}); err == nil {
		t.Fatal("NewStore accepted a nil database")
	}
	if _, err := NewStore(StoreConfig{DB: db}); err == nil {
		t.Fatal("NewStore accepted an empty directory")
	}
}

func TestInspectNeverReturnsCredentialsFromTheRevisionFile(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)

	const secret = "inspect-secret-value"
	content := []byte(`{"password":"` + secret + `"}` + "\n")
	prepared, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID: "node-1", Generation: 1, Kind: KindRecovery, Content: content,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := store.Activate(context.Background(), lease, prepared); err != nil {
		t.Fatalf("Activate: %v", err)
	}

	inspection, err := store.Inspect(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if strings.Contains(inspection.Detail, secret) {
		t.Fatalf("the inspection detail leaks the content: %q", inspection.Detail)
	}
	if inspection.Active != nil && strings.Contains(inspection.Active.ContentPath, secret) {
		t.Fatal("the revision path leaks the content")
	}
}

// TestActivateMirrorsTheRuntimeConfiguration pins the approved runtime model:
// recovery checkpoints update the stable runtime file (and the current alias)
// Xray loads, so a restart never revives a revoked credential.
func TestActivateMirrorsTheRuntimeConfiguration(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)

	if _, err := store.Activate(context.Background(), lease, prepared); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	want := recoverContent(t)
	for _, path := range []string{store.RuntimePath("node-1"), store.CurrentRuntimePath()} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read runtime file %s: %v", path, err)
		}
		if string(content) != string(want) {
			t.Fatalf("runtime file %s does not hold the checkpointed content", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat runtime file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("runtime mode = %o, want 600", info.Mode().Perm())
		}
	}
}

func TestRuntimeHashMatchesThePublishedContent(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)
	if _, err := store.Activate(context.Background(), lease, prepared); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	digest, exists, err := store.RuntimeHash("node-1")
	if err != nil || !exists {
		t.Fatalf("RuntimeHash: exists=%v err=%v", exists, err)
	}
	if digest != prepared.SHA256 {
		t.Fatalf("runtime hash = %s, want the published %s", digest, prepared.SHA256)
	}
}

// A runtime write failure must not report the revision as effective. The
// failed transaction rolls back; a retry converges the database and runtime.
func TestRuntimeWriteFailureDoesNotActivate(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)

	t.Cleanup(func() { store.testHookRuntimeWrite = nil })
	store.testHookRuntimeWrite = func() error { return errors.New("injected runtime failure") }
	if _, err := store.Activate(context.Background(), lease, prepared); err == nil {
		t.Fatal("Activate succeeded despite the runtime write failure")
	}
	var active int
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE state='ACTIVE'`).Scan(&active); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if active != 0 {
		t.Fatalf("%d ACTIVE revisions survived the failed runtime write", active)
	}
	if _, exists, err := store.RuntimeHash("node-1"); err != nil || exists {
		t.Fatalf("runtime exists=%v err=%v after the failed write, want absent", exists, err)
	}

	// Retry (crash convergence): the orphaned final file is reused, the
	// runtime is written, and the DB becomes consistent.
	store.testHookRuntimeWrite = nil
	if _, err := store.Activate(context.Background(), lease, prepared); err != nil {
		t.Fatalf("retry Activate: %v", err)
	}
	digest, exists, err := store.RuntimeHash("node-1")
	if err != nil || !exists || digest != prepared.SHA256 {
		t.Fatalf("runtime after retry = %s/%v/%v", digest, exists, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM config_revisions WHERE state='ACTIVE'`).Scan(&active); err != nil {
		t.Fatalf("count revisions: %v", err)
	}
	if active != 1 {
		t.Fatalf("%d ACTIVE revisions after retry, want 1", active)
	}
}

// External tampering of the runtime file changes its hash; deployment
// recovery compares this hash and must not trust the file.
func TestRuntimeTamperingChangesTheObservedHash(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	setGeneration(t, db, "node-1", 1)
	prepared := prepare(t, store, 1)
	if _, err := store.Activate(context.Background(), lease, prepared); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if err := os.WriteFile(store.CurrentRuntimePath(), []byte("{\"tampered\":true}\n"), 0o600); err != nil {
		t.Fatalf("tamper runtime: %v", err)
	}
	digest, exists, err := store.RuntimeHash("node-1")
	if err != nil || !exists {
		t.Fatalf("RuntimeHash: exists=%v err=%v", exists, err)
	}
	if digest == prepared.SHA256 {
		t.Fatal("the tampered runtime hash still matches the published content")
	}
}

// A revoked user must be absent from the runtime file Xray loads on restart.
func TestRevokedUserIsAbsentFromTheRuntimeFile(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	renderer := xray.NewRenderer()
	makeConfig := func(includeUser bool) []byte {
		users := []core.DesiredUser{}
		if includeUser {
			users = append(users, core.DesiredUser{
				RuntimeKey: "nd:revoked", Enabled: true,
				Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "revoked-secret"},
			})
		}
		rendered, err := renderer.Render(core.DesiredConfig{Inbounds: []core.DesiredInbound{{
			Tag: "trojan-tls", Protocol: core.ProtocolTrojan, ListenAddress: "127.0.0.1", Port: 18443,
			Enabled: true,
			TLS:     core.TLSConfig{Enabled: true, CertificatePath: "/tmp/cert.pem", KeyPath: "/tmp/key.pem"},
			Users:   users,
		}}})
		if err != nil {
			t.Fatalf("Render: %v", err)
		}
		return rendered.Content
	}
	setGeneration(t, db, "node-1", 1)
	first, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID: "node-1", Generation: 1, Kind: KindRecovery, Content: makeConfig(true),
	})
	if err != nil {
		t.Fatalf("Prepare first: %v", err)
	}
	if _, err := store.Activate(context.Background(), lease, first); err != nil {
		t.Fatalf("Activate first: %v", err)
	}
	runtime, err := os.ReadFile(store.CurrentRuntimePath())
	if err != nil {
		t.Fatalf("read runtime: %v", err)
	}
	if !strings.Contains(string(runtime), "nd:revoked") {
		t.Fatal("the runtime file does not contain the initial user")
	}
	setGeneration(t, db, "node-1", 2)
	second, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID: "node-1", Generation: 2, Kind: KindRecovery, Content: makeConfig(false),
	})
	if err != nil {
		t.Fatalf("Prepare second: %v", err)
	}
	if _, err := store.Activate(context.Background(), lease, second); err != nil {
		t.Fatalf("Activate second: %v", err)
	}
	runtime, err = os.ReadFile(store.CurrentRuntimePath())
	if err != nil {
		t.Fatalf("read runtime after revoke: %v", err)
	}
	if strings.Contains(string(runtime), "nd:revoked") || strings.Contains(string(runtime), "revoked-secret") {
		t.Fatal("the revoked user survived in the runtime file")
	}
}

// TestPrepareNamesTheCandidateWithAJSONExtension pins the fix for the real
// Xray validator: `run -test -c <path>` infers the format from the extension,
// so the candidate temp file must end in .json.
func TestPrepareNamesTheCandidateWithAJSONExtension(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	prepared := prepare(t, store, 1)
	if filepath.Ext(prepared.TempPath) != ".json" {
		t.Fatalf("candidate path %q does not end in .json", prepared.TempPath)
	}
	if !strings.HasPrefix(filepath.Base(prepared.TempPath), ".tmp-") {
		t.Fatalf("candidate %q is not marked as a temp file", prepared.TempPath)
	}
}
