package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"netdock/internal/core"
	"netdock/internal/secret"
)

const webhookAAD = "netdock/monitor-webhook/v1"

// WebhookStore persists the optional outbound notification configuration.
type WebhookStore struct {
	db      *sql.DB
	keyring *secret.Keyring
	now     func() time.Time
}

// NewWebhookStore returns a webhook store.
func NewWebhookStore(db *sql.DB, keyring *secret.Keyring) (*WebhookStore, error) {
	if db == nil || keyring == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "monitoring.NewWebhookStore", "database and keyring are required")
	}
	return &WebhookStore{db: db, keyring: keyring, now: time.Now}, nil
}

// Get returns the redacted configuration.
func (s *WebhookStore) Get(ctx context.Context) (*WebhookView, error) {
	const op = "monitoring.WebhookStore.Get"
	var view WebhookView
	var enabled int
	var ciphertext, nonce []byte
	var updated int64
	err := s.db.QueryRowContext(ctx, `
		SELECT url, enabled, secret_ciphertext, secret_nonce, updated_at_ms
		FROM monitor_webhooks WHERE id = 'default'`).Scan(&view.URL, &enabled, &ciphertext, &nonce, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return &WebhookView{Configured: false}, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read webhook: %v", err)
	}
	view.Configured = true
	view.Enabled = enabled == 1
	view.SecretSet = len(ciphertext) > 0 && len(nonce) > 0
	view.UpdatedAt = updated
	return &view, nil
}

// Enabled reports whether a webhook is configured and enabled.
func (s *WebhookStore) Enabled(ctx context.Context) (bool, error) {
	view, err := s.Get(ctx)
	if err != nil {
		return false, err
	}
	return view.Configured && view.Enabled, nil
}

// Put validates, encrypts and stores the configuration. The secret is never
// returned and is encrypted with the active keyring.
func (s *WebhookStore) Put(ctx context.Context, rawURL, rawSecret string) (*WebhookView, error) {
	const op = "monitoring.WebhookStore.Put"
	normalized, err := ValidateWebhookURL(rawURL)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	secretValue := strings.TrimSpace(rawSecret)
	if len(secretValue) < 16 || len(secretValue) > 128 {
		return nil, core.NewError(core.ErrInvalidArgument, op,
			"the webhook signing secret must be between 16 and 128 bytes")
	}
	cipher, err := s.keyring.Active()
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "load webhook key: %v", err)
	}
	ciphertext, nonce, err := cipher.Seal([]byte(secretValue), []byte(webhookAAD))
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "encrypt webhook secret: %v", err)
	}
	now := s.now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO monitor_webhooks
			(id, url, secret_ciphertext, secret_nonce, key_version, enabled, created_at_ms, updated_at_ms)
		VALUES ('default', ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET url = excluded.url,
			secret_ciphertext = excluded.secret_ciphertext,
			secret_nonce = excluded.secret_nonce,
			key_version = excluded.key_version,
			enabled = 1,
			updated_at_ms = excluded.updated_at_ms`,
		normalized, ciphertext, nonce, cipher.KeyVersion(), now, now); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "store webhook: %v", err)
	}
	return s.Get(ctx)
}

// Delete removes the webhook and its pending deliveries.
func (s *WebhookStore) Delete(ctx context.Context) error {
	const op = "monitoring.WebhookStore.Delete"
	if _, err := s.db.ExecContext(ctx, `DELETE FROM monitor_webhooks WHERE id = 'default'`); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "delete webhook: %v", err)
	}
	return nil
}

// loadSecret returns the decrypted secret for delivery.
func (s *WebhookStore) loadSecret(ctx context.Context) (string, []byte, error) {
	const op = "monitoring.WebhookStore.loadSecret"
	var rawURL string
	var ciphertext, nonce []byte
	var keyVersion int
	var enabled int
	err := s.db.QueryRowContext(ctx, `
		SELECT url, secret_ciphertext, secret_nonce, key_version, enabled
		FROM monitor_webhooks WHERE id = 'default'`).Scan(&rawURL, &ciphertext, &nonce, &keyVersion, &enabled)
	if err != nil {
		return "", nil, core.NewErrorf(core.ErrUnavailable, op, "read webhook: %v", err)
	}
	if enabled != 1 {
		return "", nil, errors.New("webhook is disabled")
	}
	cipher, err := s.keyring.For(keyVersion)
	if err != nil {
		return "", nil, core.NewErrorf(core.ErrUnavailable, op, "load webhook key: %v", err)
	}
	secretValue, err := cipher.Open(ciphertext, nonce, []byte(webhookAAD))
	if err != nil {
		return "", nil, core.NewError(core.ErrInternal, op, "decrypt webhook secret")
	}
	return rawURL, secretValue, nil
}

// ValidateWebhookURL bounds the webhook destination. It requires https, a
// public hostname or IP, no userinfo, query or fragment, and never accepts a
// loopback/private/link-local/unspecified host literal. DNS names are
// re-checked at connection time by the safe dialer.
func ValidateWebhookURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", ErrInvalidWebhook
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", ErrInvalidWebhook
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", ErrInvalidWebhook
	}
	if ip := net.ParseIP(host); ip != nil {
		if forbiddenIP(ip) {
			return "", ErrInvalidWebhook
		}
	} else if !strings.Contains(host, ".") {
		return "", ErrInvalidWebhook
	}
	return parsed.String(), nil
}

// forbiddenIP lists every address family/range that must never be a webhook
// destination.
func forbiddenIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10 CGNAT.
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 0.0.0.0/8.
		if ip4[0] == 0 {
			return true
		}
		return false
	}
	// fc00::/7 unique local.
	return len(ip) == net.IPv6len && (ip[0]&0xfe) == 0xfc
}
