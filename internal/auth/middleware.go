package auth

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// SessionContextKey is the Gin context key of the authenticated session.
const SessionContextKey = "netdock.admin_session"

// Middleware requires a valid session cookie. It never accepts a token from
// a query parameter or an arbitrary header: browsers send the HttpOnly
// cookie, and API clients can send the same cookie explicitly.
func Middleware(manager *SessionManager) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := c.Cookie(manager.CookieName())
		if err != nil || token == "" {
			unauthorized(c, "authentication required")
			return
		}
		session, err := manager.Authenticate(c.Request.Context(), token)
		if err != nil {
			unauthorized(c, "authentication required")
			return
		}
		c.Set(SessionContextKey, session)
		c.Next()
	}
}

// RequireCSRF enforces the X-CSRF-Token header for unsafe methods. The
// token is compared against the session hash in constant time.
func RequireCSRF(manager *SessionManager) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		session, ok := SessionFrom(c)
		if !ok {
			unauthorized(c, "authentication required")
			return
		}
		if !manager.ValidCSRF(session, c.GetHeader("X-CSRF-Token")) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": gin.H{"code": "CSRF_INVALID", "message": "the csrf token is missing or invalid"},
			})
			return
		}
		c.Next()
	}
}

// SessionFrom returns the authenticated session of the request.
func SessionFrom(c *gin.Context) (*Session, bool) {
	value, ok := c.Get(SessionContextKey)
	if !ok {
		return nil, false
	}
	session, ok := value.(*Session)
	return session, ok
}

func unauthorized(c *gin.Context, message string) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
		"error": gin.H{"code": "UNAUTHORIZED", "message": message},
	})
}

// LoginLimiter bounds login attempts in memory. It is deliberately simple:
// one process, one window, no external store.
type LoginLimiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	now      func() time.Time
	attempts map[string][]time.Time
}

// DefaultLoginLimit and DefaultLoginWindow bound login attempts.
const (
	DefaultLoginLimit  = 5
	DefaultLoginWindow = time.Minute
)

// NewLoginLimiter returns a limiter.
func NewLoginLimiter(max int, window time.Duration) *LoginLimiter {
	if max <= 0 {
		max = DefaultLoginLimit
	}
	if window <= 0 {
		window = DefaultLoginWindow
	}
	return &LoginLimiter{max: max, window: window, now: time.Now, attempts: map[string][]time.Time{}}
}

// Allow records an attempt and reports whether it is allowed.
func (l *LoginLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	kept := l.attempts[key][:0]
	for _, attempt := range l.attempts[key] {
		if attempt.After(cutoff) {
			kept = append(kept, attempt)
		}
	}
	if len(kept) >= l.max {
		l.attempts[key] = kept
		return false
	}
	l.attempts[key] = append(kept, now)
	return true
}

// AdminContextKey is the Gin context key of the authenticated administrator.
const AdminContextKey = "netdock.admin"

// RequireAdmin loads the administrator of the current session on every
// request, so a role change, disablement or deletion takes effect without
// re-login. It never trusts a role stored in the session or a header.
func RequireAdmin(repo *AdminRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		session, ok := SessionFrom(c)
		if !ok {
			unauthorized(c, "authentication required")
			return
		}
		admin, err := repo.Find(c.Request.Context(), session.AdminID)
		if err != nil {
			if errors.Is(err, ErrAdminNotFound) {
				unauthorized(c, "authentication required")
				return
			}
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
				"error": gin.H{"code": "UNAVAILABLE", "message": "the administrator could not be resolved"},
			})
			return
		}
		if admin.DisabledAtMs != nil {
			unauthorized(c, "authentication required")
			return
		}
		c.Set(AdminContextKey, admin)
		c.Next()
	}
}

// AdminFrom returns the authenticated administrator of the request.
func AdminFrom(c *gin.Context) (*Admin, bool) {
	value, ok := c.Get(AdminContextKey)
	if !ok {
		return nil, false
	}
	admin, ok := value.(*Admin)
	return admin, ok
}

// RequireRoles restricts a route to the listed roles.
func RequireRoles(roles ...Role) gin.HandlerFunc {
	allowed := map[Role]bool{}
	for _, role := range roles {
		allowed[role] = true
	}
	return func(c *gin.Context) {
		admin, ok := AdminFrom(c)
		if !ok {
			unauthorized(c, "authentication required")
			return
		}
		if !allowed[admin.Role] {
			forbidden(c, "FORBIDDEN", "the administrator role is not permitted for this operation")
			return
		}
		c.Next()
	}
}

// RequirePasswordChangeCompleted confines temporary-password sessions to the
// password-change endpoint. This is enforced server-side, not only by the UI.
func RequirePasswordChangeCompleted() gin.HandlerFunc {
	return func(c *gin.Context) {
		admin, ok := AdminFrom(c)
		if !ok {
			unauthorized(c, "authentication required")
			return
		}
		if admin.MustChangePassword && c.Request.URL.Path != "/api/v1/portal/change-password" && c.Request.URL.Path != "/api/v1/auth/me" {
			forbidden(c, "PASSWORD_CHANGE_REQUIRED", "the temporary password must be changed")
			return
		}
		c.Next()
	}
}

// ViewerReadOnly rejects unsafe methods for a VIEWER. Authentication, CSRF
// and the administrator lookup run first, so this only narrows an already
// authenticated request.
func ViewerReadOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		if admin, ok := AdminFrom(c); ok && admin.Role == RoleViewer {
			forbidden(c, "READ_ONLY", "a viewer may only perform read operations")
			return
		}
		c.Next()
	}
}

func forbidden(c *gin.Context, code, message string) {
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"error": gin.H{"code": code, "message": message},
	})
}
