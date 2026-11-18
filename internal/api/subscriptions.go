package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/subscription"
)

// subscriptionTokenDTO is the redacted token metadata. It never contains the
// token, its HMAC or a URL.
type subscriptionTokenDTO struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	Label        string `json:"label"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	ExpiresAtMs  *int64 `json:"expires_at_ms,omitempty"`
	RevokedAtMs  *int64 `json:"revoked_at_ms,omitempty"`
	LastUsedAtMs *int64 `json:"last_used_at_ms,omitempty"`
}

func toSubscriptionTokenDTO(token subscription.Token) subscriptionTokenDTO {
	return subscriptionTokenDTO{
		ID: token.ID, UserID: token.UserID, Label: token.Label,
		CreatedAtMs: token.CreatedAtMs, ExpiresAtMs: token.ExpiresAtMs,
		RevokedAtMs: token.RevokedAtMs, LastUsedAtMs: token.LastUsedAtMs,
	}
}

// subscriptionCreatedDTO is returned exactly once by create and rotate.
type subscriptionCreatedDTO struct {
	Token        string               `json:"token"`
	URL          string               `json:"url"`
	URLComplete  bool                 `json:"url_complete"`
	Subscription subscriptionTokenDTO `json:"subscription"`
}

func (s *server) listSubscriptions(c *gin.Context) {
	tokens, err := s.cfg.Subscriptions.List(c.Request.Context(), strings.TrimSpace(c.Query("user_id")))
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]subscriptionTokenDTO, 0, len(tokens))
	for _, token := range tokens {
		out = append(out, toSubscriptionTokenDTO(token))
	}
	c.JSON(http.StatusOK, gin.H{"subscriptions": out})
}

func (s *server) subscriptionURL(c *gin.Context) {
	url, complete, err := s.cfg.Subscriptions.URL(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": url, "url_complete": complete})
}

// subscriptionCreateRequest is the only accepted creation body.
type subscriptionCreateRequest struct {
	UserID      string `json:"user_id"`
	Label       string `json:"label"`
	ExpiresAtMs *int64 `json:"expires_at_ms"`
}

func (s *server) createSubscription(c *gin.Context) {
	var req subscriptionCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	created, err := s.cfg.Subscriptions.Create(c.Request.Context(), req.UserID, req.Label,
		req.ExpiresAtMs, adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "subscription.create", "subscription", "", map[string]any{
			"user_id": req.UserID, "error_code": "SUBSCRIPTION_CREATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "subscription.create", "subscription", created.Token.ID, map[string]any{
		"user_id": created.Token.UserID, "subscription_id": created.Token.ID,
		"label": created.Token.Label,
	})
	c.JSON(http.StatusCreated, subscriptionCreatedDTO{
		Token: created.Plaintext, URL: created.URL, URLComplete: created.URLComplete,
		Subscription: toSubscriptionTokenDTO(created.Token),
	})
}

func (s *server) rotateSubscription(c *gin.Context) {
	tokenID := c.Param("id")
	created, err := s.cfg.Subscriptions.Rotate(c.Request.Context(), tokenID, adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "subscription.rotate", "subscription", tokenID, map[string]any{
			"subscription_id": tokenID, "error_code": "SUBSCRIPTION_ROTATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "subscription.rotate", "subscription", created.Token.ID, map[string]any{
		"user_id": created.Token.UserID, "subscription_id": created.Token.ID,
		"previous_id": tokenID,
	})
	c.JSON(http.StatusCreated, subscriptionCreatedDTO{
		Token: created.Plaintext, URL: created.URL, URLComplete: created.URLComplete,
		Subscription: toSubscriptionTokenDTO(created.Token),
	})
}

func (s *server) revokeSubscription(c *gin.Context) {
	tokenID := c.Param("id")
	if err := s.cfg.Subscriptions.Revoke(c.Request.Context(), tokenID); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "subscription.revoke", "subscription", tokenID, map[string]any{
			"subscription_id": tokenID, "error_code": "SUBSCRIPTION_REVOKE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "subscription.revoke", "subscription", tokenID, map[string]any{
		"subscription_id": tokenID,
	})
	c.Status(http.StatusNoContent)
}

func (s *server) previewSubscription(c *gin.Context) {
	tokenID := c.Param("id")
	format, err := subscription.ParseFormat(strings.TrimSpace(c.Query("format")))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_FORMAT", "the subscription format is invalid")
		return
	}
	rendered, err := s.cfg.Subscriptions.Preview(c.Request.Context(), tokenID, format)
	if err != nil {
		if errors.Is(err, subscription.ErrUserInactive) {
			writeError(c, http.StatusConflict, "SUBSCRIPTION_USER_INACTIVE", "the user cannot receive a subscription")
			return
		}
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "subscription.preview", "subscription", tokenID, map[string]any{
		"subscription_id": tokenID, "format": string(format), "warnings": len(rendered.Warnings),
	})
	c.Header("Cache-Control", "no-store")
	c.Header("X-NetDock-Warnings", itoaHeader(len(rendered.Warnings)))
	c.Data(http.StatusOK, rendered.ContentType, rendered.Content)
}

// publicSubscription is deliberately unauthenticated. Its response shape does
// not distinguish unknown, revoked, expired and inactive-user tokens.
func (s *server) publicSubscription(c *gin.Context) {
	rawToken := c.Param("token")
	if !s.allowPublicSubscription(c, rawToken) {
		return
	}
	format, err := subscription.ParseFormat(strings.TrimSpace(c.Query("format")))
	if err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_FORMAT", "the subscription format is invalid")
		return
	}
	rendered, err := s.cfg.Subscriptions.Public(c.Request.Context(), rawToken, format,
		c.GetHeader("User-Agent"), c.ClientIP())
	if err != nil {
		// One shape for every unavailable token: no enumeration oracle.
		c.Header("Cache-Control", "no-store")
		c.Header("X-Robots-Tag", "noindex")
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the subscription is not available")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("X-Robots-Tag", "noindex")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-NetDock-Warnings", itoaHeader(len(rendered.Warnings)))
	c.Header("X-NetDock-Config-Revision", strconv.FormatInt(rendered.Revision, 10))
	c.Data(http.StatusOK, rendered.ContentType, rendered.Content)
}

func (s *server) subscriptionLanding(c *gin.Context) {
	c.Redirect(http.StatusFound, "/")
}

func (s *server) allowPublicSubscription(c *gin.Context, rawToken string) bool {
	if s.cfg.SubscriptionIPLimiter != nil && !s.cfg.SubscriptionIPLimiter.Allow(c.ClientIP()) {
		writeError(c, http.StatusTooManyRequests, "RATE_LIMITED", "too many subscription requests")
		return false
	}
	if s.cfg.SubscriptionTokenLimiter != nil && !s.cfg.SubscriptionTokenLimiter.Allow(sha256Hex(rawToken)) {
		writeError(c, http.StatusTooManyRequests, "RATE_LIMITED", "too many subscription requests")
		return false
	}
	return true
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func adminID(c *gin.Context) string {
	admin, ok := auth.AdminFrom(c)
	if !ok || admin == nil {
		return ""
	}
	return admin.ID
}

func itoaHeader(value int) string { return strconv.Itoa(value) }
