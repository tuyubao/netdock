package subscription

import "errors"

// ErrConfigRevisionConflict reports an optimistic concurrency conflict.
var ErrConfigRevisionConflict = errors.New("subscription: configuration revision conflict")

type GroupType string

const (
	GroupSelect   GroupType = "select"
	GroupURLTest  GroupType = "url_test"
	GroupFallback GroupType = "fallback"
)

type RuleType string

const (
	RuleDomain        RuleType = "domain"
	RuleDomainSuffix  RuleType = "domain_suffix"
	RuleDomainKeyword RuleType = "domain_keyword"
	RuleIPCIDR        RuleType = "ip_cidr"
	RuleIPCIDR6       RuleType = "ip_cidr6"
	RuleGeoIP         RuleType = "geoip"
)

// Config is the instance-wide, credential-free subscription configuration.
type Config struct {
	Revision         int64         `json:"revision"`
	Title            string        `json:"title"`
	Description      string        `json:"description"`
	DefaultPolicy    string        `json:"default_policy"`
	ClashMixedPort   uint16        `json:"clash_mixed_port"`
	SurgeLogLevel    string        `json:"surge_log_level"`
	ClientCards      []ClientCard  `json:"client_cards"`
	Groups           []PolicyGroup `json:"groups"`
	Rules            []RoutingRule `json:"rules"`
	UpdatedAtMs      int64         `json:"updated_at_ms"`
	UpdatedByAdminID string        `json:"updated_by_admin_id,omitempty"`
}

type ClientCard struct {
	Client   string `json:"client"`
	Enabled  bool   `json:"enabled"`
	Position int    `json:"position"`
}

type PolicyGroup struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Type            GroupType     `json:"type"`
	Position        int           `json:"position"`
	TestURL         string        `json:"test_url"`
	IntervalSeconds int           `json:"interval_seconds"`
	Members         []GroupMember `json:"members"`
}

type GroupMember struct {
	Target   string `json:"target"`
	Position int    `json:"position"`
}

type RoutingRule struct {
	ID        string   `json:"id"`
	Enabled   bool     `json:"enabled"`
	Type      RuleType `json:"type"`
	Value     string   `json:"value"`
	Policy    string   `json:"policy"`
	NoResolve bool     `json:"no_resolve"`
	Position  int      `json:"position"`
}
