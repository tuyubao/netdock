package audit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"netdock/internal/audit"
	"netdock/internal/database"
	"netdock/internal/secret"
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

func testRepo(t *testing.T) (*audit.Repository, *sql.DB) {
	t.Helper()
	db := testDB(t)
	return audit.NewRepository(db, secret.NewRedactor()), db
}

func TestEvent_NewEventAssignsIDAndTimestamp(t *testing.T) {
	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	if e.ID == "" {
		t.Error("event ID is empty")
	}
	if e.CreatedAtMs <= 0 {
		t.Errorf("CreatedAtMs = %d, want a positive UTC unix millisecond timestamp", e.CreatedAtMs)
	}
	if e.Action != "user.create" || e.ResourceType != "user" || e.Outcome != audit.OutcomeSuccess {
		t.Errorf("unexpected event fields: %+v", e)
	}
}

func TestEvent_IDsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		e := audit.NewEvent("a", "b", audit.OutcomeSuccess)
		if seen[e.ID] {
			t.Fatalf("duplicate event ID %q", e.ID)
		}
		seen[e.ID] = true
	}
}

func TestRepository_AppendPersistsEvent(t *testing.T) {
	repo, db := testRepo(t)
	ctx := context.Background()

	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	e.ActorType = audit.ActorAdmin
	e.ActorID = "admin-1"
	e.ResourceID = "user-1"
	e.RequestID = "req-1"
	e.Details = map[string]any{"display_name": "alice"}

	if err := repo.Append(ctx, e); err != nil {
		t.Fatalf("Append: %v", err)
	}

	var (
		id, actorType, actorID, action, resourceType, resourceID, requestID, outcome, details string
		createdAt                                                                             int64
	)
	err := db.QueryRow(
		`SELECT id,actor_type,actor_id,action,resource_type,resource_id,request_id,outcome,details_json,created_at_ms
		 FROM audit_logs WHERE id=?`, e.ID).
		Scan(&id, &actorType, &actorID, &action, &resourceType, &resourceID, &requestID, &outcome, &details, &createdAt)
	if err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	if actorType != string(audit.ActorAdmin) || actorID != "admin-1" {
		t.Errorf("actor = %s/%s, want ADMIN/admin-1", actorType, actorID)
	}
	if action != "user.create" || resourceType != "user" || resourceID != "user-1" {
		t.Errorf("unexpected action/resource: %s %s %s", action, resourceType, resourceID)
	}
	if requestID != "req-1" || outcome != string(audit.OutcomeSuccess) {
		t.Errorf("unexpected request/outcome: %s %s", requestID, outcome)
	}
	if createdAt <= 0 {
		t.Errorf("created_at_ms = %d, want positive", createdAt)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(details), &parsed); err != nil {
		t.Fatalf("details_json is not valid JSON: %v", err)
	}
	if parsed["display_name"] != "alice" {
		t.Errorf("details = %v, want display_name alice", parsed)
	}
}

func TestRepository_AppendRedactsSecretsInDetails(t *testing.T) {
	repo, db := testRepo(t)
	ctx := context.Background()

	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	e.Details = map[string]any{
		"username": "alice",
		"password": "hunter2",
		"token":    "subscription-token",
		"nested":   map[string]any{"secret": "trojan-secret"},
	}
	if err := repo.Append(ctx, e); err != nil {
		t.Fatalf("Append: %v", err)
	}

	var details string
	if err := db.QueryRow(`SELECT details_json FROM audit_logs WHERE id=?`, e.ID).Scan(&details); err != nil {
		t.Fatalf("read details: %v", err)
	}
	for _, leak := range []string{"hunter2", "subscription-token", "trojan-secret"} {
		if strings.Contains(details, leak) {
			t.Errorf("audit details contain the plaintext %q: %s", leak, details)
		}
	}
	if !strings.Contains(details, "alice") {
		t.Errorf("audit details dropped a non-sensitive value: %s", details)
	}
}

func TestRepository_AppendStoresEmptyObjectForNilDetails(t *testing.T) {
	repo, db := testRepo(t)
	e := audit.NewEvent("system.boot", "system", audit.OutcomeSuccess)
	if err := repo.Append(context.Background(), e); err != nil {
		t.Fatalf("Append: %v", err)
	}
	var details string
	if err := db.QueryRow(`SELECT details_json FROM audit_logs WHERE id=?`, e.ID).Scan(&details); err != nil {
		t.Fatalf("read details: %v", err)
	}
	if details != "{}" {
		t.Errorf("details_json = %q, want {}", details)
	}
}

func TestRepository_AppendRejectsInvalidEvents(t *testing.T) {
	repo, _ := testRepo(t)
	ctx := context.Background()

	cases := []struct {
		name  string
		event audit.Event
	}{
		{"empty action", audit.Event{ActorType: audit.ActorSystem, Outcome: audit.OutcomeSuccess, ResourceType: "user"}},
		{"empty resource type", audit.Event{ActorType: audit.ActorSystem, Outcome: audit.OutcomeSuccess, Action: "a"}},
		{"invalid actor type", audit.Event{ActorType: "ROBOT", Outcome: audit.OutcomeSuccess, Action: "a", ResourceType: "r"}},
		{"invalid outcome", audit.Event{ActorType: audit.ActorSystem, Outcome: "MAYBE", Action: "a", ResourceType: "r"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := repo.Append(ctx, tc.event); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestRepository_AppendGeneratesIDWhenMissing(t *testing.T) {
	repo, db := testRepo(t)
	e := audit.Event{ActorType: audit.ActorSystem, Outcome: audit.OutcomeSuccess, Action: "a", ResourceType: "r"}
	if err := repo.Append(context.Background(), e); err != nil {
		t.Fatalf("Append: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("audit_logs rows = %d, want 1", count)
	}
}

func TestRepository_RejectsUpdate(t *testing.T) {
	repo, db := testRepo(t)
	ctx := context.Background()

	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	e.Details = map[string]any{"value": "original"}
	if err := repo.Append(ctx, e); err != nil {
		t.Fatalf("Append: %v", err)
	}

	err := repo.Update(ctx, e.ID, map[string]any{"value": "tampered"})
	if !errors.Is(err, audit.ErrAppendOnly) {
		t.Fatalf("Update error = %v, want ErrAppendOnly", err)
	}

	var details string
	if err := db.QueryRow(`SELECT details_json FROM audit_logs WHERE id=?`, e.ID).Scan(&details); err != nil {
		t.Fatalf("read details: %v", err)
	}
	if !strings.Contains(details, "original") {
		t.Fatalf("the stored audit record was modified: %s", details)
	}
}

func TestRepository_RejectsDelete(t *testing.T) {
	repo, db := testRepo(t)
	ctx := context.Background()

	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	if err := repo.Append(ctx, e); err != nil {
		t.Fatalf("Append: %v", err)
	}

	err := repo.Delete(ctx, e.ID)
	if !errors.Is(err, audit.ErrAppendOnly) {
		t.Fatalf("Delete error = %v, want ErrAppendOnly", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("audit_logs rows = %d, want 1", count)
	}
}

func TestRepository_ConcurrentAppendsAreAllPersisted(t *testing.T) {
	repo, db := testRepo(t)
	ctx := context.Background()

	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := audit.NewEvent("concurrent.append", "test", audit.OutcomeSuccess)
			e.Details = map[string]any{"index": i}
			errs <- repo.Append(ctx, e)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Append: %v", err)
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

func TestRepository_AppendIsAtomic(t *testing.T) {
	// A repository whose details cannot be serialized must not leave a
	// partially written row behind.
	repo, db := testRepo(t)
	e := audit.NewEvent("user.create", "user", audit.OutcomeSuccess)
	e.Details = map[string]any{"bad": make(chan int)}

	if err := repo.Append(context.Background(), e); err == nil {
		t.Fatal("expected an error for details that cannot be serialized")
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("audit_logs rows = %d, want 0", count)
	}
}
