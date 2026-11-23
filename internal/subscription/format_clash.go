package subscription

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

type managedClashDocument struct {
	MixedPort   uint16              `yaml:"mixed-port"`
	Mode        string              `yaml:"mode"`
	LogLevel    string              `yaml:"log-level"`
	IPv6        bool                `yaml:"ipv6"`
	AllowLAN    bool                `yaml:"allow-lan"`
	BindAddress string              `yaml:"bind-address"`
	DNS         managedClashDNS     `yaml:"dns"`
	Proxies     []clashProxy        `yaml:"proxies"`
	ProxyGroups []managedClashGroup `yaml:"proxy-groups"`
	Rules       []string            `yaml:"rules"`
}

type managedClashDNS struct {
	Enable             bool     `yaml:"enable"`
	IPv6               bool     `yaml:"ipv6"`
	EnhancedMode       string   `yaml:"enhanced-mode"`
	Nameservers        []string `yaml:"nameserver,omitempty"`
	Fallback           []string `yaml:"fallback,omitempty"`
	DefaultNameservers []string `yaml:"default-nameserver,omitempty"`
	ProxyNameservers   []string `yaml:"proxy-server-nameserver,omitempty"`
	FakeIPRange        string   `yaml:"fake-ip-range,omitempty"`
	FakeIPFilter       []string `yaml:"fake-ip-filter,omitempty"`
	RespectRules       bool     `yaml:"respect-rules"`
}

type managedClashGroup struct {
	Name              string   `yaml:"name"`
	Type              string   `yaml:"type"`
	Proxies           []string `yaml:"proxies"`
	URL               string   `yaml:"url,omitempty"`
	Interval          int      `yaml:"interval,omitempty"`
	Lazy              bool     `yaml:"lazy,omitempty"`
	Timeout           int      `yaml:"timeout,omitempty"`
	MaxFailedTimes    int      `yaml:"max-failed-times,omitempty"`
	DefaultSelected   string   `yaml:"default-selected,omitempty"`
	IncludeAllProxies bool     `yaml:"include-all-proxies,omitempty"`
	Filter            string   `yaml:"filter,omitempty"`
	ExcludeFilter     string   `yaml:"exclude-filter,omitempty"`
	ExpectedStatus    string   `yaml:"expected-status,omitempty"`
	DisableUDP        bool     `yaml:"disable-udp,omitempty"`
	Hidden            bool     `yaml:"hidden,omitempty"`
	Strategy          string   `yaml:"strategy,omitempty"`
}

func renderManagedClash(profile *Profile, cfg *Config) ([]byte, error) {
	doc := managedClashDocument{
		MixedPort: cfg.ClashMixedPort, Mode: cfg.Clash.Mode, LogLevel: cfg.Clash.LogLevel,
		IPv6: cfg.Clash.IPv6, AllowLAN: cfg.Clash.AllowLAN, BindAddress: cfg.Clash.BindAddress,
		DNS: managedClashDNS{
			Enable: cfg.Clash.DNS.Enabled, IPv6: cfg.Clash.DNS.IPv6, EnhancedMode: cfg.Clash.DNS.EnhancedMode,
			Nameservers: cfg.Clash.DNS.Nameservers, Fallback: cfg.Clash.DNS.FallbackNameservers,
			DefaultNameservers: cfg.Clash.DNS.DefaultNameservers, ProxyNameservers: cfg.Clash.DNS.ProxyNameservers,
			FakeIPRange: cfg.Clash.DNS.FakeIPRange, FakeIPFilter: cfg.Clash.DNS.FakeIPFilter, RespectRules: cfg.Clash.DNS.RespectRules,
		},
	}
	proxyNames := make([]string, 0, len(profile.Proxies))
	for _, proxy := range profile.Proxies {
		proxyNames = append(proxyNames, proxy.Name)
		doc.Proxies = append(doc.Proxies, clashProxy{
			Name: proxy.Name, Type: strings.ToLower(string(proxy.Protocol)), Server: proxy.Host, Port: proxy.Port,
			Password: secretFor(proxy.Protocol, proxy.Secret, true), UUID: secretFor(proxy.Protocol, proxy.Secret, false),
			SNI: proxy.ServerName, ALPN: proxy.ALPN, SkipCertVerify: false, UDP: true,
		})
	}
	groupNames := groupNameMap(cfg)
	for _, group := range cfg.Groups {
		members, err := resolveMembers(group.Members, groupNames, proxyNames)
		if err != nil {
			return nil, err
		}
		item := managedClashGroup{Name: group.Name, Type: clashGroupType(group.Type), Proxies: members,
			Lazy: group.Clash.Lazy, Timeout: group.Clash.TimeoutMs, MaxFailedTimes: group.Clash.MaxFailedTimes,
			DefaultSelected: group.Clash.DefaultSelected, IncludeAllProxies: group.Clash.IncludeAllProxies,
			Filter: group.Clash.Filter, ExcludeFilter: group.Clash.ExcludeFilter, ExpectedStatus: group.Clash.ExpectedStatus,
			DisableUDP: group.Clash.DisableUDP, Hidden: group.Clash.Hidden, Strategy: group.Clash.Strategy}
		if group.Type == GroupURLTest || group.Type == GroupFallback {
			item.URL, item.Interval = group.TestURL, group.IntervalSeconds
		}
		doc.ProxyGroups = append(doc.ProxyGroups, item)
	}
	for _, rule := range cfg.Rules {
		if rule.Enabled && rule.Type != RuleUserAgent {
			doc.Rules = append(doc.Rules, renderRule(rule, groupNames))
		}
	}
	doc.Rules = append(doc.Rules, "MATCH,"+resolvePolicy(cfg.DefaultPolicy, groupNames))
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(doc); err != nil {
		return nil, fmt.Errorf("subscription: encode managed Clash: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("subscription: close managed Clash encoder: %w", err)
	}
	return buffer.Bytes(), nil
}

func clashLogLevel(level string) string {
	if level == "verbose" {
		return "debug"
	}
	if level == "notify" {
		return "info"
	}
	return level
}

func clashGroupType(value GroupType) string {
	if value == GroupURLTest || value == GroupLoadBalance {
		return strings.ReplaceAll(string(value), "_", "-")
	}
	return string(value)
}

func groupNameMap(cfg *Config) map[string]string {
	out := make(map[string]string, len(cfg.Groups))
	for _, group := range cfg.Groups {
		out[group.ID] = group.Name
	}
	return out
}

func resolveMembers(members []GroupMember, groupNames map[string]string, proxyNames []string) ([]string, error) {
	var out []string
	for _, member := range members {
		switch member.Target {
		case "ALL_PROXIES":
			out = append(out, proxyNames...)
		case "DIRECT":
			out = append(out, "DIRECT")
		default:
			name, ok := groupNames[member.Target]
			if !ok {
				return nil, fmt.Errorf("subscription: unknown group member %q", member.Target)
			}
			out = append(out, name)
		}
	}
	return out, nil
}

func resolvePolicy(policy string, groupNames map[string]string) string {
	if name, ok := groupNames[policy]; ok {
		return name
	}
	return policy
}

func renderRule(rule RoutingRule, groupNames map[string]string) string {
	types := map[RuleType]string{
		RuleDomain: "DOMAIN", RuleDomainSuffix: "DOMAIN-SUFFIX", RuleDomainKeyword: "DOMAIN-KEYWORD",
		RuleIPCIDR: "IP-CIDR", RuleIPCIDR6: "IP-CIDR6", RuleGeoIP: "GEOIP", RuleUserAgent: "USER-AGENT",
	}
	out := types[rule.Type] + "," + rule.Value + "," + resolvePolicy(rule.Policy, groupNames)
	if rule.NoResolve {
		out += ",no-resolve"
	}
	return out
}
