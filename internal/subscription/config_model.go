package subscription

import "errors"

// ErrConfigRevisionConflict reports an optimistic concurrency conflict.
var ErrConfigRevisionConflict = errors.New("subscription: configuration revision conflict")

type GroupType string

const (
	GroupSelect      GroupType = "select"
	GroupURLTest     GroupType = "url_test"
	GroupFallback    GroupType = "fallback"
	GroupLoadBalance GroupType = "load_balance"
)

type RuleType string

const (
	RuleDomain        RuleType = "domain"
	RuleDomainSuffix  RuleType = "domain_suffix"
	RuleDomainKeyword RuleType = "domain_keyword"
	RuleIPCIDR        RuleType = "ip_cidr"
	RuleIPCIDR6       RuleType = "ip_cidr6"
	RuleGeoIP         RuleType = "geoip"
	RuleUserAgent     RuleType = "user_agent"
)

// Config is the instance-wide, credential-free subscription configuration.
type Config struct {
	Revision         int64         `json:"revision"`
	Title            string        `json:"title"`
	Description      string        `json:"description"`
	DefaultPolicy    string        `json:"default_policy"`
	ClashMixedPort   uint16        `json:"clash_mixed_port"`
	SurgeLogLevel    string        `json:"surge_log_level"`
	Clash            ClashOptions  `json:"clash"`
	Surge            SurgeOptions  `json:"surge"`
	ClientCards      []ClientCard  `json:"client_cards"`
	Groups           []PolicyGroup `json:"groups"`
	Rules            []RoutingRule `json:"rules"`
	UpdatedAtMs      int64         `json:"updated_at_ms"`
	UpdatedByAdminID string        `json:"updated_by_admin_id,omitempty"`
}

type ClashOptions struct {
	Mode        string          `json:"mode"`
	LogLevel    string          `json:"log_level"`
	IPv6        bool            `json:"ipv6"`
	AllowLAN    bool            `json:"allow_lan"`
	BindAddress string          `json:"bind_address"`
	DNS         ClashDNSOptions `json:"dns"`
}

type ClashDNSOptions struct {
	Enabled             bool     `json:"enabled"`
	IPv6                bool     `json:"ipv6"`
	EnhancedMode        string   `json:"enhanced_mode"`
	Nameservers         []string `json:"nameservers"`
	FallbackNameservers []string `json:"fallback_nameservers"`
	DefaultNameservers  []string `json:"default_nameservers"`
	ProxyNameservers    []string `json:"proxy_nameservers"`
	FakeIPRange         string   `json:"fake_ip_range"`
	FakeIPFilter        []string `json:"fake_ip_filter"`
	RespectRules        bool     `json:"respect_rules"`
}

type SurgeOptions struct {
	LogLevel           string   `json:"log_level"`
	DNSServers         []string `json:"dns_servers"`
	SkipProxy          []string `json:"skip_proxy"`
	IPv6               bool     `json:"ipv6"`
	ProxyTestURL       string   `json:"proxy_test_url"`
	InternetTestURL    string   `json:"internet_test_url"`
	TestTimeoutSeconds int      `json:"test_timeout_seconds"`
}

func defaultClashOptions() ClashOptions {
	return ClashOptions{Mode: "rule", LogLevel: "info", BindAddress: "*", DNS: ClashDNSOptions{
		Enabled: true, EnhancedMode: "fake-ip", DefaultNameservers: []string{"223.5.5.5"},
		Nameservers: []string{"https://dns.alidns.com/dns-query"}, FakeIPRange: "198.18.0.1/16",
		FakeIPFilter: []string{"*.lan", "+.local"},
	}}
}

func defaultSurgeOptions() SurgeOptions {
	return SurgeOptions{LogLevel: "info", DNSServers: []string{"system"}, TestTimeoutSeconds: 5}
}

type ClientCard struct {
	Client   string `json:"client"`
	Enabled  bool   `json:"enabled"`
	Position int    `json:"position"`
}

type PolicyGroup struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Type            GroupType         `json:"type"`
	Position        int               `json:"position"`
	TestURL         string            `json:"test_url"`
	IntervalSeconds int               `json:"interval_seconds"`
	Members         []GroupMember     `json:"members"`
	Clash           ClashGroupOptions `json:"clash"`
	Surge           SurgeGroupOptions `json:"surge"`
}

type ClashGroupOptions struct {
	Lazy              bool   `json:"lazy"`
	TimeoutMs         int    `json:"timeout_ms"`
	MaxFailedTimes    int    `json:"max_failed_times"`
	DefaultSelected   string `json:"default_selected"`
	IncludeAllProxies bool   `json:"include_all_proxies"`
	Filter            string `json:"filter"`
	ExcludeFilter     string `json:"exclude_filter"`
	ExpectedStatus    string `json:"expected_status"`
	DisableUDP        bool   `json:"disable_udp"`
	Hidden            bool   `json:"hidden"`
	Strategy          string `json:"strategy"`
}

type SurgeGroupOptions struct {
	TimeoutSeconds    int    `json:"timeout_seconds"`
	EvaluateBeforeUse bool   `json:"evaluate_before_use"`
	NoAlert           bool   `json:"no_alert"`
	Hidden            bool   `json:"hidden"`
	IconURL           string `json:"icon_url"`
	Category          string `json:"category"`
	UnderlyingProxy   string `json:"underlying_proxy"`
	Persistent        bool   `json:"persistent"`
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
