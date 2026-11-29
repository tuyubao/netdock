// Package subscription owns per-user subscription tokens, the authoritative
// subscription profile built from desired state, and the four supported
// encoders. Encoders never query the database; they receive one Profile.
package subscription

import (
	"errors"
	"time"

	"netdock/internal/core"
)

// Format is a supported subscription representation.
type Format string

const (
	// FormatLinks is the standard share-URI list.
	FormatLinks Format = "links"
	// FormatNetDock is the NetDock JSON document.
	FormatNetDock Format = "netdock"
	// FormatSingBox is a sing-box outbound document.
	FormatSingBox Format = "singbox"
	// FormatClash is a Clash Meta YAML document.
	FormatClash Format = "clash"
	// FormatSurge is a Surge 5 configuration document.
	FormatSurge Format = "surge"
	// FormatV2Ray is a base64-encoded list of standard share URIs.
	FormatV2Ray Format = "v2ray"
)

// ParseFormat validates a format name. An empty value means links.
func ParseFormat(value string) (Format, error) {
	switch Format(value) {
	case "", FormatLinks:
		return FormatLinks, nil
	case FormatNetDock, FormatSingBox, FormatClash, FormatSurge, FormatV2Ray:
		return Format(value), nil
	default:
		return "", ErrInvalidFormat
	}
}

// ContentType returns the response content type of a format.
func (f Format) ContentType() string {
	switch f {
	case FormatNetDock, FormatSingBox:
		return "application/json; charset=utf-8"
	case FormatClash:
		return "application/yaml; charset=utf-8"
	case FormatSurge:
		return "text/plain; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

// Error classes.
var (
	// ErrTokenNotFound is deliberately shared by unknown, expired, revoked and
	// inactive-user tokens so the public endpoint cannot be used to enumerate
	// token state.
	ErrTokenNotFound = errors.New("subscription: token is not available")
	// ErrInvalidFormat marks an unsupported representation.
	ErrInvalidFormat = errors.New("subscription: unsupported format")
	// ErrUserInactive marks an existing token whose user cannot receive a
	// subscription. The public endpoint maps it to ErrTokenNotFound.
	ErrUserInactive = errors.New("subscription: user is not active")
	// ErrInvalidExpiry marks an expiry that is not in the future.
	ErrInvalidExpiry = errors.New("subscription: expiry must be in the future")
)

// Token is the redacted representation of a subscription token.
type Token struct {
	ID           string
	UserID       string
	Label        string
	CreatedAtMs  int64
	ExpiresAtMs  *int64
	RevokedAtMs  *int64
	LastUsedAtMs *int64
}

// Revoked reports whether the token has been revoked.
func (t Token) Revoked() bool { return t.RevokedAtMs != nil }

// Expired reports whether the token expiry has passed at now.
func (t Token) Expired(now time.Time) bool {
	return t.ExpiresAtMs != nil && *t.ExpiresAtMs <= now.UnixMilli()
}

// Proxy is one credential-bearing proxy of a profile. Secret exists only in
// memory.
type Proxy struct {
	Name       string
	Protocol   core.Protocol
	Host       string
	Port       uint32
	ServerName string
	ALPN       []string
	Secret     string
}

// Profile is the single internal representation shared by all encoders.
type Profile struct {
	DisplayName string
	Proxies     []Proxy
	Warnings    []string
	GeneratedAt time.Time
}

// Rendered is one encoded subscription response.
type Rendered struct {
	Format      Format
	ContentType string
	Content     []byte
	Warnings    []string
	Revision    int64
}

type LandingPage struct {
	Content  []byte
	Revision int64
	Nonce    string
}

// Created is the one-time result of token creation or rotation. Plaintext is
// returned exactly once and never persisted.
type Created struct {
	Token       Token
	Plaintext   string
	URL         string
	URLComplete bool
}

// OwnerCurrent is the recoverable current subscription returned only to its authenticated owner.
type OwnerCurrent struct {
	Token Token
	URLs  map[Format]string
}
