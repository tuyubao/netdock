package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestAdminRolesDefaultToOwnerAndAuthenticateWithRole(t *testing.T) {
	repo := newAdminRepo(t, testDB(t))
	ctx := context.Background()
	owner, err := repo.Create(ctx, "owner", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if owner.Role != RoleOwner {
		t.Fatalf("default role = %s, want OWNER", owner.Role)
	}
	admin, err := repo.CreateWithRole(ctx, "admin", "correct horse battery staple", RoleAdmin)
	if err != nil {
		t.Fatalf("CreateWithRole admin: %v", err)
	}
	if admin.Role != RoleAdmin {
		t.Fatalf("role = %s, want ADMIN", admin.Role)
	}
	viewer, err := repo.CreateWithRole(ctx, "viewer", "correct horse battery staple", RoleViewer)
	if err != nil {
		t.Fatalf("CreateWithRole viewer: %v", err)
	}
	if viewer.Role != RoleViewer {
		t.Fatalf("role = %s, want VIEWER", viewer.Role)
	}
	if _, err := repo.CreateWithRole(ctx, "bad", "correct horse battery staple", Role("SUPERUSER")); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("invalid role error = %v, want ErrInvalidRole", err)
	}
	authenticated, err := repo.Authenticate(ctx, "viewer", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if authenticated.Role != RoleViewer || authenticated.ID != viewer.ID {
		t.Fatalf("authenticated = %+v", authenticated)
	}
	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("list length = %d, want 3", len(list))
	}
}

func TestAdminRoleChangesProtectTheLastOwner(t *testing.T) {
	repo := newAdminRepo(t, testDB(t))
	ctx := context.Background()
	first, err := repo.Create(ctx, "owner-one", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err := repo.CreateWithRole(ctx, "owner-two", "correct horse battery staple", RoleOwner)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if _, err := repo.UpdateRole(ctx, first.ID, second.ID, RoleAdmin); err != nil {
		t.Fatalf("demote second owner: %v", err)
	}
	if _, err := repo.UpdateRole(ctx, first.ID, first.ID, RoleAdmin); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demote last owner error = %v, want ErrLastOwner", err)
	}
	if err := repo.Delete(ctx, first.ID, first.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("delete last owner error = %v, want ErrLastOwner", err)
	}
	if _, err := repo.UpdateRole(ctx, first.ID, "missing", RoleAdmin); !errors.Is(err, ErrAdminNotFound) {
		t.Fatalf("missing target error = %v, want ErrAdminNotFound", err)
	}
	if _, err := repo.UpdateRole(ctx, first.ID, second.ID, Role("ROOT")); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("invalid role error = %v, want ErrInvalidRole", err)
	}
	if err := repo.Delete(ctx, first.ID, second.ID); err != nil {
		t.Fatalf("delete non-owner: %v", err)
	}
}

func TestConcurrentLastOwnerDemotionsLeaveOneOwner(t *testing.T) {
	repo := newAdminRepo(t, testDB(t))
	ctx := context.Background()
	first, err := repo.Create(ctx, "owner-one", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	second, err := repo.CreateWithRole(ctx, "owner-two", "correct horse battery staple", RoleOwner)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, target := range []string{first.ID, second.ID} {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			_, err := repo.UpdateRole(ctx, first.ID, target, RoleViewer)
			results <- err
		}(target)
	}
	wg.Wait()
	close(results)
	succeeded, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrLastOwner):
			refused++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("succeeded=%d refused=%d, want exactly one demotion", succeeded, refused)
	}
}
