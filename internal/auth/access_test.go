package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type accessEnv struct {
	engine   *gin.Engine
	repo     *AdminRepository
	sessions *SessionManager
	admins   map[string]*Admin
}

func newAccessEnv(t *testing.T) *accessEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := testDB(t)
	repo := newAdminRepo(t, db)
	ctx := context.Background()
	owner, err := repo.Create(ctx, "owner", "correct horse battery staple")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	admin, err := repo.CreateWithRole(ctx, "admin", "correct horse battery staple", RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := repo.CreateWithRole(ctx, "viewer", "correct horse battery staple", RoleViewer)
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	sessions, err := NewSessionManager(db, SessionConfig{TTL: time.Hour, Secure: false})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	engine := gin.New()
	protected := engine.Group("")
	protected.Use(Middleware(sessions), RequireCSRF(sessions), RequireAdmin(repo), ViewerReadOnly())
	protected.GET("/read", func(c *gin.Context) {
		admin, ok := AdminFrom(c)
		if !ok {
			c.JSON(500, gin.H{"error": "no admin"})
			return
		}
		c.JSON(200, gin.H{"role": admin.Role})
	})
	protected.POST("/mutate", func(c *gin.Context) { c.JSON(200, gin.H{"ok": true}) })
	protected.GET("/owner-only", RequireRoles(RoleOwner), func(c *gin.Context) { c.Status(200) })
	return &accessEnv{engine: engine, repo: repo, sessions: sessions,
		admins: map[string]*Admin{"owner": owner, "admin": admin, "viewer": viewer}}
}

func (e *accessEnv) session(t *testing.T, name string) (string, string) {
	t.Helper()
	admin := e.admins[name]
	_, token, csrf, err := e.sessions.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return token, csrf
}

func (e *accessEnv) request(t *testing.T, method, path, token, csrf string) int {
	t.Helper()
	request := httptest.NewRequest(method, path, nil)
	request.AddCookie(&http.Cookie{Name: e.sessions.CookieName(), Value: token})
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response := httptest.NewRecorder()
	e.engine.ServeHTTP(response, request)
	return response.Code
}

func TestViewerIsReadOnlyAndAdminCannotManageAdmins(t *testing.T) {
	e := newAccessEnv(t)
	viewerToken, viewerCSRF := e.session(t, "viewer")
	if code := e.request(t, http.MethodGet, "/read", viewerToken, ""); code != http.StatusOK {
		t.Fatalf("viewer read = %d, want 200", code)
	}
	if code := e.request(t, http.MethodPost, "/mutate", viewerToken, viewerCSRF); code != http.StatusForbidden {
		t.Fatalf("viewer mutation = %d, want 403", code)
	}
	if code := e.request(t, http.MethodGet, "/owner-only", viewerToken, ""); code != http.StatusForbidden {
		t.Fatalf("viewer owner route = %d, want 403", code)
	}

	adminToken, adminCSRF := e.session(t, "admin")
	if code := e.request(t, http.MethodPost, "/mutate", adminToken, adminCSRF); code != http.StatusOK {
		t.Fatalf("admin mutation = %d, want 200", code)
	}
	if code := e.request(t, http.MethodGet, "/owner-only", adminToken, ""); code != http.StatusForbidden {
		t.Fatalf("admin owner route = %d, want 403", code)
	}

	ownerToken, ownerCSRF := e.session(t, "owner")
	if code := e.request(t, http.MethodGet, "/owner-only", ownerToken, ""); code != http.StatusOK {
		t.Fatalf("owner route = %d, want 200", code)
	}
	if code := e.request(t, http.MethodPost, "/mutate", ownerToken, ownerCSRF); code != http.StatusOK {
		t.Fatalf("owner mutation = %d, want 200", code)
	}
}

func TestRoleChangesTakeEffectOnTheExistingSession(t *testing.T) {
	e := newAccessEnv(t)
	owner := e.admins["owner"]
	viewer := e.admins["viewer"]
	viewerToken, viewerCSRF := e.session(t, "viewer")
	if _, err := e.repo.UpdateRole(context.Background(), owner.ID, viewer.ID, RoleAdmin); err != nil {
		t.Fatalf("promote viewer: %v", err)
	}
	if code := e.request(t, http.MethodPost, "/mutate", viewerToken, viewerCSRF); code != http.StatusOK {
		t.Fatalf("promoted mutation = %d, want 200", code)
	}
	if _, err := e.repo.UpdateRole(context.Background(), owner.ID, viewer.ID, RoleViewer); err != nil {
		t.Fatalf("demote viewer: %v", err)
	}
	if code := e.request(t, http.MethodPost, "/mutate", viewerToken, viewerCSRF); code != http.StatusForbidden {
		t.Fatalf("demoted mutation = %d, want 403", code)
	}
	if err := e.repo.Delete(context.Background(), owner.ID, viewer.ID); err != nil {
		t.Fatalf("delete viewer: %v", err)
	}
	if code := e.request(t, http.MethodGet, "/read", viewerToken, ""); code != http.StatusUnauthorized {
		t.Fatalf("deleted admin read = %d, want 401", code)
	}
}
