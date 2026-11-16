package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/subscription"
)

type subscriptionConfigRequest struct {
	ExpectedRevision int64                      `json:"expected_revision"`
	Title            string                     `json:"title"`
	Description      string                     `json:"description"`
	DefaultPolicy    string                     `json:"default_policy"`
	ClashMixedPort   uint16                     `json:"clash_mixed_port"`
	SurgeLogLevel    string                     `json:"surge_log_level"`
	ClientCards      []subscription.ClientCard  `json:"client_cards"`
	Groups           []subscription.PolicyGroup `json:"groups"`
	Rules            []subscription.RoutingRule `json:"rules"`
}

func (r subscriptionConfigRequest) config() subscription.Config {
	return subscription.Config{
		Title: r.Title, Description: r.Description, DefaultPolicy: r.DefaultPolicy,
		ClashMixedPort: r.ClashMixedPort, SurgeLogLevel: r.SurgeLogLevel,
		ClientCards: r.ClientCards, Groups: r.Groups, Rules: r.Rules,
	}
}

func (s *server) getSubscriptionConfig(c *gin.Context) {
	cfg, err := s.cfg.Subscriptions.Config(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, cfg)
}

func decodeSubscriptionConfig(c *gin.Context) (subscriptionConfigRequest, bool) {
	var req subscriptionConfigRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return req, false
	}
	return req, true
}

func (s *server) validateSubscriptionConfig(c *gin.Context) {
	req, ok := decodeSubscriptionConfig(c)
	if !ok {
		return
	}
	normalized, problems := s.cfg.Subscriptions.ValidateConfig(req.config())
	c.JSON(http.StatusOK, gin.H{"valid": len(problems) == 0, "errors": problems, "config": normalized})
}

func (s *server) previewSubscriptionConfig(c *gin.Context) {
	req, ok := decodeSubscriptionConfig(c)
	if !ok {
		return
	}
	format, err := subscription.ParseFormat(strings.TrimSpace(c.Query("format")))
	if err != nil || (format != subscription.FormatClash && format != subscription.FormatSurge) {
		writeError(c, http.StatusBadRequest, "INVALID_FORMAT", "the subscription format is invalid")
		return
	}
	rendered, problems, err := s.cfg.Subscriptions.PreviewConfig(req.config(), format)
	if err != nil {
		mapError(c, err)
		return
	}
	if len(problems) != 0 {
		c.JSON(http.StatusBadRequest, gin.H{"valid": false, "errors": problems})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-NetDock-Warnings", itoaHeader(len(rendered.Warnings)))
	c.Data(http.StatusOK, rendered.ContentType, rendered.Content)
}

func (s *server) updateSubscriptionConfig(c *gin.Context) {
	req, ok := decodeSubscriptionConfig(c)
	if !ok {
		return
	}
	saved, problems, err := s.cfg.Subscriptions.UpdateConfig(c.Request.Context(), req.ExpectedRevision, req.config(), adminID(c))
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "subscription.config.update", "subscription_config", "singleton", map[string]any{
			"expected_revision": req.ExpectedRevision, "error_code": configUpdateErrorCode(err),
		})
		mapError(c, err)
		return
	}
	if len(problems) != 0 {
		s.audit(c, nil, audit.OutcomeFailure, "subscription.config.update", "subscription_config", "singleton", map[string]any{
			"expected_revision": req.ExpectedRevision, "error_code": "VALIDATION_FAILED", "error_count": len(problems),
		})
		c.JSON(http.StatusBadRequest, gin.H{"valid": false, "errors": problems})
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "subscription.config.update", "subscription_config", "singleton", map[string]any{
		"revision": saved.Revision, "group_count": len(saved.Groups), "rule_count": len(saved.Rules),
	})
	c.JSON(http.StatusOK, saved)
}

func configUpdateErrorCode(err error) string {
	if errors.Is(err, subscription.ErrConfigRevisionConflict) {
		return "REVISION_CONFLICT"
	}
	return "SUBSCRIPTION_CONFIG_UPDATE_FAILED"
}
