package subscription

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"netdock/internal/core"
	"netdock/internal/user"
)

// ServiceConfig wires the token store and the authoritative user state.
type ServiceConfig struct {
	// Tokens is the token store.
	Tokens *TokenService
	// Users is the user repository that owns credential material.
	Users *user.Repository
	// Configs stores the instance-wide client configuration.
	Configs *ConfigStore
	// PublicBaseURL is the externally reachable management origin. It must be
	// an https URL without userinfo, query or fragment. Empty yields relative
	// URLs and marks them incomplete.
	PublicBaseURL string
	// Now is the clock; tests inject one.
	Now func() time.Time
}

// Service implements token lifecycle, profile construction and rendering.
type Service struct {
	tokens  *TokenService
	users   *user.Repository
	configs *ConfigStore
	baseURL *url.URL
	now     func() time.Time
}

// NewService returns a subscription service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Tokens == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewService", "token service is required")
	}
	if cfg.Users == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewService", "user repository is required")
	}
	if cfg.Configs == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewService", "config store is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	var base *url.URL
	if strings.TrimSpace(cfg.PublicBaseURL) != "" {
		parsed, err := url.Parse(cfg.PublicBaseURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
			parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, core.NewError(core.ErrInvalidArgument, "subscription.NewService",
				"public_base_url must be an https origin without userinfo, query or fragment")
		}
		base = parsed
	}
	return &Service{tokens: cfg.Tokens, users: cfg.Users, configs: cfg.Configs, baseURL: base, now: now}, nil
}

func (s *Service) Config(ctx context.Context) (*Config, error) {
	return s.configs.Get(ctx)
}

func (s *Service) ValidateConfig(input Config) (Config, []FieldError) {
	return NormalizeAndValidateConfig(input)
}

func (s *Service) UpdateConfig(ctx context.Context, expectedRevision int64, input Config, adminID string) (*Config, []FieldError, error) {
	normalized, problems := NormalizeAndValidateConfig(input)
	if len(problems) != 0 {
		return nil, problems, nil
	}
	preview := &Profile{DisplayName: "Preview", GeneratedAt: s.now(), Proxies: []Proxy{{
		Name: "Preview Trojan", Protocol: core.ProtocolTrojan, Host: "preview.example.com", Port: 443,
		ServerName: "preview.example.com", Secret: "preview-credential",
	}}}
	for _, format := range []Format{FormatClash, FormatSurge} {
		if _, _, err := RenderClient(preview, &normalized, format); err != nil {
			return nil, []FieldError{{Path: "config", Code: "render", Message: err.Error()}}, nil
		}
	}
	saved, err := s.configs.Replace(ctx, expectedRevision, normalized, adminID)
	return saved, nil, err
}

func (s *Service) PreviewConfig(input Config, format Format) (*Rendered, []FieldError, error) {
	normalized, problems := NormalizeAndValidateConfig(input)
	if len(problems) != 0 {
		return nil, problems, nil
	}
	profile := &Profile{DisplayName: "Preview", GeneratedAt: s.now(), Proxies: []Proxy{
		{Name: "Preview Trojan", Protocol: core.ProtocolTrojan, Host: "preview.example.com", Port: 443,
			ServerName: "preview.example.com", Secret: "preview-credential"},
	}}
	content, warnings, err := RenderClient(profile, &normalized, format)
	if err != nil {
		return nil, nil, err
	}
	return &Rendered{Format: format, ContentType: format.ContentType(), Content: content, Warnings: warnings}, nil, nil
}

// Create issues a token and returns its one-time plaintext and URL.
func (s *Service) Create(ctx context.Context, userID, label string, expiresAt *int64, adminID string) (*Created, error) {
	token, plaintext, err := s.tokens.Create(ctx, userID, label, expiresAt, adminID)
	if err != nil {
		return nil, err
	}
	link, complete := s.tokenURL(plaintext)
	return &Created{Token: *token, Plaintext: plaintext, URL: link, URLComplete: complete}, nil
}

// Rotate revokes a token and returns the new one-time plaintext and URL.
func (s *Service) Rotate(ctx context.Context, tokenID, adminID string) (*Created, error) {
	token, plaintext, err := s.tokens.Rotate(ctx, tokenID, adminID)
	if err != nil {
		return nil, err
	}
	link, complete := s.tokenURL(plaintext)
	return &Created{Token: *token, Plaintext: plaintext, URL: link, URLComplete: complete}, nil
}

// Revoke invalidates a token.
func (s *Service) Revoke(ctx context.Context, tokenID string) error {
	return s.tokens.Revoke(ctx, tokenID)
}

// List returns redacted token metadata.
func (s *Service) List(ctx context.Context, userID string) ([]Token, error) {
	return s.tokens.List(ctx, userID)
}

// URL returns the recoverable base subscription URL for an authorized operator.
func (s *Service) URL(ctx context.Context, tokenID string) (string, bool, error) {
	plaintext, err := s.tokens.Recover(ctx, tokenID)
	if err != nil {
		return "", false, err
	}
	link, complete := s.tokenURL(plaintext)
	return link, complete, nil
}

// Current returns the authenticated owner's current token metadata and format URLs.
func (s *Service) Current(ctx context.Context, userID, actorID string) (*OwnerCurrent, error) {
	token, plaintext, err := s.tokens.Current(ctx, userID, actorID)
	if err != nil {
		return nil, err
	}
	return &OwnerCurrent{Token: *token, URLs: map[Format]string{
		FormatClash: s.formatURL(plaintext, string(FormatClash), s.baseURL),
		FormatSurge: s.formatURL(plaintext, string(FormatSurge), s.baseURL),
		FormatV2Ray: s.formatURL(plaintext, string(FormatV2Ray), s.baseURL),
	}}, nil
}

// Preview renders a token for an authenticated administrator. It never
// requires the plaintext token.
func (s *Service) Preview(ctx context.Context, tokenID string, format Format) (*Rendered, error) {
	token, err := s.tokens.Find(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	if token.Revoked() || token.Expired(s.now()) {
		return nil, ErrTokenNotFound
	}
	return s.renderForUser(ctx, token.UserID, format)
}

// Public resolves a plaintext token and renders it. Every token-state failure
// and an inactive user collapse to ErrTokenNotFound to prevent enumeration.
func (s *Service) Public(ctx context.Context, plaintext string, format Format, userAgent, clientIP string) (*Rendered, error) {
	token, err := s.tokens.Resolve(ctx, plaintext)
	if err != nil {
		return nil, ErrTokenNotFound
	}
	rendered, err := s.renderForUser(ctx, token.UserID, format)
	if err != nil {
		if errors.Is(err, ErrUserInactive) {
			return nil, ErrTokenNotFound
		}
		return nil, err
	}
	s.tokens.MarkUsed(ctx, token.ID, userAgent, clientIP)
	return rendered, nil
}

func (s *Service) renderForUser(ctx context.Context, userID string, format Format) (*Rendered, error) {
	profile, err := s.buildProfile(ctx, userID)
	if err != nil {
		return nil, err
	}
	cfg, err := s.configs.Get(ctx)
	if err != nil {
		return nil, err
	}
	var content []byte
	warnings := append([]string(nil), profile.Warnings...)
	if format == FormatClash || format == FormatSurge {
		content, warnings, err = RenderClient(profile, cfg, format)
	} else {
		content, err = Render(profile, format)
	}
	if err != nil {
		return nil, err
	}
	return &Rendered{Format: format, ContentType: format.ContentType(), Content: content,
		Warnings: warnings, Revision: cfg.Revision}, nil
}

func (s *Service) buildProfile(ctx context.Context, userID string) (*Profile, error) {
	material, err := s.users.SubscriptionMaterial(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(material.Status, "ACTIVE") {
		return nil, ErrUserInactive
	}
	profile := &Profile{DisplayName: material.DisplayName, GeneratedAt: s.now()}
	seen := map[string]int{}
	for _, item := range material.Proxies {
		if item.AdvertisedHost == "" || item.AdvertisedPort == nil || *item.AdvertisedPort == 0 {
			profile.Warnings = append(profile.Warnings,
				"inbound "+quoteName(item.InboundTag)+" has no advertised_host/advertised_port; link omitted")
			continue
		}
		if item.Protocol != core.ProtocolTrojan && item.Protocol != core.ProtocolVLESS {
			profile.Warnings = append(profile.Warnings,
				"inbound "+quoteName(item.InboundTag)+" uses an unsupported protocol; link omitted")
			continue
		}
		name := item.InboundTag
		seen[name]++
		if count := seen[name]; count > 1 {
			name = name + " #" + strconv.Itoa(count)
		}
		profile.Proxies = append(profile.Proxies, Proxy{
			Name: name, Protocol: item.Protocol, Host: item.AdvertisedHost,
			Port: *item.AdvertisedPort, ServerName: item.ServerName,
			ALPN: append([]string(nil), item.ALPN...), Secret: item.Secret,
		})
	}
	return profile, nil
}

func (s *Service) tokenURL(plaintext string) (string, bool) {
	path := "/s/" + url.PathEscape(plaintext)
	if s.baseURL == nil {
		return path, false
	}
	copied := *s.baseURL
	copied.Path = strings.TrimSuffix(copied.Path, "/") + path
	return copied.String(), true
}

func quoteName(value string) string {
	if value == "" {
		return "(unnamed)"
	}
	return `"` + strings.ReplaceAll(value, `"`, `'`) + `"`
}
