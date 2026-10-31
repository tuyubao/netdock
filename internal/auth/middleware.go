package auth

import (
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
