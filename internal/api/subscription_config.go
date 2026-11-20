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
	Clash            subscription.ClashOptions  `json:"clash"`
	Surge            subscription.SurgeOptions  `json:"surge"`
	ClientCards      []subscription.ClientCard  `json:"client_cards"`
	Groups           []subscription.PolicyGroup `json:"groups"`
	Rules            []subscription.RoutingRule `json:"rules"`
}

type subscriptionSourceParseRequest struct {
	Config subscriptionConfigRequest `json:"config"`
	Source string                    `json:"source"`
}

func (r subscriptionConfigRequest) config() subscription.Config {
	return subscription.Config{
		Title: r.Title, Description: r.Description, DefaultPolicy: r.DefaultPolicy,
		ClashMixedPort: r.ClashMixedPort, SurgeLogLevel: r.SurgeLogLevel,
		Clash: r.Clash, Surge: r.Surge,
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
	if err != nil {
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

func editableSubscriptionFormat(c *gin.Context) (subscription.Format, bool) {
	format, err := subscription.ParseFormat(strings.TrimSpace(c.Query("format")))
	if err != nil || (format != subscription.FormatClash && format != subscription.FormatSurge) {
		writeError(c, http.StatusBadRequest, "INVALID_FORMAT", "the subscription format is invalid")
		return "", false
	}
	return format, true
}

func (s *server) renderSubscriptionConfigSource(c *gin.Context) {
	format, ok := editableSubscriptionFormat(c)
	if !ok {
		return
	}
	req, ok := decodeSubscriptionConfig(c)
	if !ok {
		return
	}
	normalized, problems := s.cfg.Subscriptions.ValidateConfig(req.config())
	if len(problems) != 0 {
		c.JSON(http.StatusBadRequest, gin.H{"valid": false, "errors": problems})
		return
	}
	source, err := subscription.RenderEditableSource(normalized, format)
	if err != nil {
		mapError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"source": string(source)})
}

func (s *server) parseSubscriptionConfigSource(c *gin.Context) {
	format, ok := editableSubscriptionFormat(c)
	if !ok {
		return
	}
	var req subscriptionSourceParseRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	current := req.Config.config()
	current.Revision = req.Config.ExpectedRevision
	parsed, problems := subscription.ParseEditableSource(current, format, []byte(req.Source))
	if len(problems) != 0 {
		// Validation is an expected editor result: keep the draft on the client
		// and return structured line errors through the normal response path.
		c.JSON(http.StatusOK, gin.H{"valid": false, "errors": problems})
		return
	}
	c.JSON(http.StatusOK, gin.H{"valid": true, "errors": []subscription.SourceError{}, "config": parsed})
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
