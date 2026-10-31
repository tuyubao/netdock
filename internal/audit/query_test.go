package audit_test

import (
	"context"
	"errors"
	"testing"

	"netdock/internal/audit"
)

func appendAudit(t *testing.T, repo *audit.Repository, action string, outcome audit.Outcome, actor, resource string, at int64) *audit.Event {
	t.Helper()
	event := audit.NewEvent(action, resource, outcome)
	event.ActorID = actor
	event.ResourceID = resource
	event.CreatedAtMs = at
	event.Details = map[string]any{"node_id": "node-1", "generation": at}
	if err := repo.Append(context.Background(), event); err != nil {
		t.Fatalf("Append: %v", err)
	}
	return &event
}

func TestAuditQueryFiltersPaginatesAndCounts(t *testing.T) {
	repo, _ := testRepo(t)
	appendAudit(t, repo, "user.create", audit.OutcomeSuccess, "admin-1", "user", 1000)
	appendAudit(t, repo, "user.create", audit.OutcomeFailure, "admin-2", "user", 2000)
	appendAudit(t, repo, "inbound.update", audit.OutcomeSuccess, "admin-1", "inbound", 3000)
	appendAudit(t, repo, "user.revoke", audit.OutcomeSuccess, "admin-2", "user", 4000)
	appendAudit(t, repo, "config.deploy", audit.OutcomeFailure, "admin-1", "deployment", 5000)

	ctx := context.Background()
	result, err := repo.Query(ctx, audit.QueryFilter{Action: "user.create"})
	if err != nil {
		t.Fatalf("Query action: %v", err)
	}
	if result.Total != 2 || len(result.Entries) != 2 {
		t.Fatalf("action result = %+v", result)
	}
	if result.Entries[0].CreatedAtMs != 2000 || result.Entries[1].CreatedAtMs != 1000 {
		t.Fatalf("order = %d, %d; want newest first", result.Entries[0].CreatedAtMs, result.Entries[1].CreatedAtMs)
	}
	if result.Entries[0].Details["node_id"] != "node-1" {
		t.Fatalf("details = %+v", result.Entries[0].Details)
	}

	result, err = repo.Query(ctx, audit.QueryFilter{
		Outcome: audit.OutcomeSuccess, ActorID: "admin-1", SinceMs: 2000, UntilMs: 4000,
	})
	if err != nil {
		t.Fatalf("Query combined: %v", err)
	}
	if result.Total != 1 || result.Entries[0].Action != "inbound.update" {
		t.Fatalf("combined = %+v", result)
	}

	result, err = repo.Query(ctx, audit.QueryFilter{Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("Query page: %v", err)
	}
	if result.Total != 5 || len(result.Entries) != 2 ||
		result.Entries[0].CreatedAtMs != 4000 || result.Entries[1].CreatedAtMs != 3000 {
		t.Fatalf("page = %+v", result)
	}
}

func TestAuditQueryRejectsUnboundedOrInvalidInput(t *testing.T) {
	repo, _ := testRepo(t)
	ctx := context.Background()
	cases := []audit.QueryFilter{
		{Limit: 1000},
		{Limit: -1},
		{Offset: -1},
		{Offset: audit.MaxAuditOffset + 1},
		{Outcome: "MAYBE"},
		{SinceMs: 5000, UntilMs: 1000},
		{SinceMs: 0, UntilMs: audit.MaxAuditSpanMs + 1},
		{Action: string(make([]byte, 200))},
	}
	for index, filter := range cases {
		if _, err := repo.Query(ctx, filter); !errors.Is(err, audit.ErrInvalidQuery) {
			t.Fatalf("case %d error = %v, want ErrInvalidQuery", index, err)
		}
	}
}
