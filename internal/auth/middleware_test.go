package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestMiddlewareRequiresSessionAndCSRF(t *testing.T) {
	db := testDB(t)
	repo := newAdminRepo(t, db)
	admin, err := repo.Create(context.Background(), "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	manager, err := NewSessionManager(db, SessionConfig{TTL: time.Hour})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}
	_, token, csrf, err := manager.Create(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("session Create: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/protected", Middleware(manager), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	router.POST("/protected", Middleware(manager), RequireCSRF(manager), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// No cookie.
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/protected", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("no-cookie status = %d, want 401", response.Code)
	}

	// Cookie, GET needs no CSRF token.
	request := httptest.NewRequest(http.MethodGet, "/protected", nil)
	request.AddCookie(manager.Cookie(token))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated GET status = %d, want 200", response.Code)
	}

	// Cookie, POST without CSRF.
	request = httptest.NewRequest(http.MethodPost, "/protected", nil)
	request.AddCookie(manager.Cookie(token))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", response.Code)
	}

	// Cookie and CSRF.
	request = httptest.NewRequest(http.MethodPost, "/protected", nil)
	request.AddCookie(manager.Cookie(token))
	request.Header.Set("X-CSRF-Token", csrf)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST with CSRF status = %d, want 200", response.Code)
	}
}
