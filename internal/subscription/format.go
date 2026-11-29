package subscription

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"netdock/internal/core"
)

// Render encodes a profile in the requested format. The profile is the only
// input: no encoder can read the database or widen the exposed material.
func Render(profile *Profile, format Format) ([]byte, error) {
	if profile == nil {
		return nil, fmt.Errorf("subscription: profile is required")
	}
	switch format {
	case FormatLinks:
		return renderLinks(profile)
	case FormatV2Ray:
		links, err := renderLinks(profile)
		if err != nil {
			return nil, err
		}
		encoded := make([]byte, base64.StdEncoding.EncodedLen(len(links)))
		base64.StdEncoding.Encode(encoded, links)
		return encoded, nil
	case FormatNetDock:
		return renderNetDockJSON(profile)
	case FormatSingBox:
		return renderSingBoxJSON(profile)
	case FormatClash:
		return renderClashYAML(profile)
	default:
		return nil, ErrInvalidFormat
	}
}

// RenderClient builds a complete managed client configuration. Both inputs
// are copied/validated so the pure renderer never relies on frontend checks.
func RenderClient(profile *Profile, cfg *Config, format Format) ([]byte, []string, error) {
	if profile == nil || len(profile.Proxies) == 0 {
		return nil, nil, fmt.Errorf("subscription: at least one proxy is required")
	}
	if cfg == nil {
		return nil, nil, fmt.Errorf("subscription: client configuration is required")
	}
	normalized, problems := NormalizeAndValidateConfig(*cfg)
	if len(problems) > 0 {
		return nil, nil, fmt.Errorf("subscription: invalid client configuration at %s: %s", problems[0].Path, problems[0].Message)
	}
	prepared, err := prepareClientProfile(profile)
	if err != nil {
		return nil, nil, err
	}
	disambiguateProxyNames(prepared, &normalized)
	switch format {
	case FormatClash:
		content, err := renderManagedClash(prepared, &normalized)
		warnings := append([]string(nil), profile.Warnings...)
		skipped := 0
		for _, rule := range normalized.Rules {
			if rule.Enabled && rule.Type == RuleUserAgent {
				skipped++
			}
		}
		if skipped > 0 {
			warnings = append(warnings, fmt.Sprintf("Clash skipped %d USER-AGENT rule(s): this rule type is not supported", skipped))
		}
		return content, warnings, err
	case FormatSurge:
		return renderManagedSurge(prepared, &normalized)
	case FormatSingBox:
		content, err := renderManagedSingBox(prepared, &normalized)
		return content, append([]string(nil), profile.Warnings...), err
	case FormatNetDock:
		content, err := renderManagedNetDock(prepared, &normalized)
		return content, append([]string(nil), profile.Warnings...), err
	default:
		content, err := Render(prepared, format)
		return content, append([]string(nil), profile.Warnings...), err
	}
}

func disambiguateProxyNames(profile *Profile, cfg *Config) {
	used := map[string]bool{"direct": true, "reject": true}
	for _, group := range cfg.Groups {
		used[strings.ToLower(group.Name)] = true
	}
	for index := range profile.Proxies {
		base := profile.Proxies[index].Name
		candidate := base
		if used[strings.ToLower(candidate)] {
			candidate = base + " (proxy)"
		}
		for suffix := 2; used[strings.ToLower(candidate)]; suffix++ {
			candidate = base + " (proxy " + strconv.Itoa(suffix) + ")"
		}
		profile.Proxies[index].Name = candidate
		used[strings.ToLower(candidate)] = true
	}
}

func prepareClientProfile(profile *Profile) (*Profile, error) {
	prepared := *profile
	prepared.Proxies = make([]Proxy, len(profile.Proxies))
	seen := map[string]int{}
	for index, proxy := range profile.Proxies {
		proxy.ALPN = append([]string(nil), proxy.ALPN...)
		proxy.Name = strings.TrimSpace(proxy.Name)
		if proxy.Name == "" || unsafeText(proxy.Name) || proxy.Host == "" || proxy.Port == 0 || proxy.Secret == "" || strings.ContainsAny(proxy.Host, "\r\n,=[]") {
			return nil, fmt.Errorf("subscription: proxy %d contains unsafe or incomplete fields", index)
		}
		seen[proxy.Name]++
		if seen[proxy.Name] > 1 {
			proxy.Name += " #" + strconv.Itoa(seen[proxy.Name])
		}
		prepared.Proxies[index] = proxy
	}
	prepared.Warnings = append([]string(nil), profile.Warnings...)
	return &prepared, nil
}

func renderLinks(profile *Profile) ([]byte, error) {
	var out strings.Builder
	for _, proxy := range profile.Proxies {
		link, err := shareLink(proxy)
		if err != nil {
			return nil, err
		}
		out.WriteString(link)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

func shareLink(proxy Proxy) (string, error) {
	var scheme string
	switch proxy.Protocol {
	case core.ProtocolTrojan:
		scheme = "trojan"
	case core.ProtocolVLESS:
		scheme = "vless"
	default:
		return "", fmt.Errorf("subscription: unsupported protocol %q", proxy.Protocol)
	}
	if proxy.Host == "" || proxy.Port == 0 || proxy.Secret == "" {
		return "", fmt.Errorf("subscription: incomplete proxy")
	}
	query := url.Values{}
	query.Set("security", "tls")
	query.Set("type", "tcp")
	if proxy.ServerName != "" {
		query.Set("sni", proxy.ServerName)
	}
	if len(proxy.ALPN) > 0 {
		query.Set("alpn", strings.Join(proxy.ALPN, ","))
	}
	if proxy.Protocol == core.ProtocolVLESS {
		query.Set("encryption", "none")
	}
	link := url.URL{
		Scheme:   scheme,
		User:     url.User(proxy.Secret),
		Host:     net.JoinHostPort(proxy.Host, strconv.Itoa(int(proxy.Port))),
		RawQuery: query.Encode(),
		Fragment: proxy.Name,
	}
	return link.String(), nil
}

type netDockDocument struct {
	Version      int            `json:"version"`
	GeneratedAt  string         `json:"generated_at"`
	User         string         `json:"user"`
	Proxies      []netDockProxy `json:"proxies"`
	Warnings     []string       `json:"warnings,omitempty"`
	PolicyGroups []PolicyGroup  `json:"policy_groups,omitempty"`
	RoutingRules []RoutingRule  `json:"routing_rules,omitempty"`
	FinalPolicy  string         `json:"final_policy,omitempty"`
}

func renderManagedNetDock(profile *Profile, cfg *Config) ([]byte, error) {
	content, err := renderNetDockJSON(profile)
	if err != nil {
		return nil, err
	}
	var document netDockDocument
	if err := json.Unmarshal(content, &document); err != nil {
		return nil, err
	}
	document.PolicyGroups = cfg.Groups
	document.RoutingRules = cfg.Rules
	document.FinalPolicy = cfg.DefaultPolicy
	return json.MarshalIndent(document, "", "  ")
}

type netDockProxy struct {
	Name       string     `json:"name"`
	Protocol   string     `json:"protocol"`
	Server     string     `json:"server"`
	ServerPort uint32     `json:"server_port"`
	TLS        netDockTLS `json:"tls"`
	Password   string     `json:"password,omitempty"`
	UUID       string     `json:"uuid,omitempty"`
}

type netDockTLS struct {
	Enabled    bool     `json:"enabled"`
	ServerName string   `json:"server_name,omitempty"`
	ALPN       []string `json:"alpn,omitempty"`
}

func renderNetDockJSON(profile *Profile) ([]byte, error) {
	document := netDockDocument{
		Version: 1, GeneratedAt: formatTime(profile.GeneratedAt),
		User: profile.DisplayName, Warnings: profile.Warnings,
		Proxies: make([]netDockProxy, 0, len(profile.Proxies)),
	}
	for _, proxy := range profile.Proxies {
		document.Proxies = append(document.Proxies, netDockProxy{
			Name: proxy.Name, Protocol: strings.ToLower(string(proxy.Protocol)),
			Server: proxy.Host, ServerPort: proxy.Port,
			TLS:      netDockTLS{Enabled: true, ServerName: proxy.ServerName, ALPN: proxy.ALPN},
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
		})
	}
	return json.MarshalIndent(document, "", "  ")
}

type singBoxDocument struct {
	Outbounds []singBoxOutbound `json:"outbounds"`
	Route     *singBoxRoute     `json:"route,omitempty"`
}

type singBoxOutbound struct {
	Type       string      `json:"type"`
	Tag        string      `json:"tag"`
	Server     string      `json:"server"`
	ServerPort uint32      `json:"server_port"`
	Password   string      `json:"password,omitempty"`
	UUID       string      `json:"uuid,omitempty"`
	TLS        *singBoxTLS `json:"tls,omitempty"`
	Outbounds  []string    `json:"outbounds,omitempty"`
}

type singBoxRoute struct {
	Rules []map[string]any `json:"rules"`
	Final string           `json:"final"`
}

type singBoxTLS struct {
	Enabled    bool     `json:"enabled"`
	ServerName string   `json:"server_name,omitempty"`
	ALPN       []string `json:"alpn,omitempty"`
}

func renderSingBoxJSON(profile *Profile) ([]byte, error) {
	document := singBoxDocument{Outbounds: make([]singBoxOutbound, 0, len(profile.Proxies))}
	for _, proxy := range profile.Proxies {
		document.Outbounds = append(document.Outbounds, singBoxOutbound{
			Type: strings.ToLower(string(proxy.Protocol)), Tag: proxy.Name,
			Server: proxy.Host, ServerPort: proxy.Port,
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
			TLS:      &singBoxTLS{Enabled: true, ServerName: proxy.ServerName, ALPN: proxy.ALPN},
		})
	}
	return marshalJSON(document)
}

func renderManagedSingBox(profile *Profile, cfg *Config) ([]byte, error) {
	content, err := renderSingBoxJSON(profile)
	if err != nil {
		return nil, err
	}
	var document singBoxDocument
	if err := json.Unmarshal(content, &document); err != nil {
		return nil, err
	}
	proxyNames := make([]string, 0, len(profile.Proxies))
	for _, proxy := range profile.Proxies {
		proxyNames = append(proxyNames, proxy.Name)
	}
	groupNames := groupNameMap(cfg)
	for _, group := range cfg.Groups {
		members, err := resolveMembers(group.Members, groupNames, proxyNames)
		if err != nil {
			return nil, err
		}
		document.Outbounds = append(document.Outbounds, singBoxOutbound{Type: "selector", Tag: group.Name, Outbounds: members})
	}
	route := &singBoxRoute{Final: resolvePolicy(cfg.DefaultPolicy, groupNames)}
	for _, rule := range cfg.Rules {
		if !rule.Enabled {
			continue
		}
		item := map[string]any{"outbound": resolvePolicy(rule.Policy, groupNames)}
		supported := true
		switch rule.Type {
		case RuleDomain:
			item["domain"] = []string{rule.Value}
		case RuleDomainSuffix:
			item["domain_suffix"] = []string{rule.Value}
		case RuleDomainKeyword:
			item["domain_keyword"] = []string{rule.Value}
		case RuleIPCIDR, RuleIPCIDR6:
			item["ip_cidr"] = []string{rule.Value}
		case RuleGeoIP:
			item["geoip"] = []string{rule.Value}
		default:
			supported = false
		}
		if supported {
			route.Rules = append(route.Rules, item)
		}
	}
	document.Route = route
	return marshalJSON(document)
}

type clashDocument struct {
	Proxies []clashProxy `yaml:"proxies"`
}

type clashProxy struct {
	Name           string   `yaml:"name"`
	Type           string   `yaml:"type"`
	Server         string   `yaml:"server"`
	Port           uint32   `yaml:"port"`
	Password       string   `yaml:"password,omitempty"`
	UUID           string   `yaml:"uuid,omitempty"`
	SNI            string   `yaml:"sni,omitempty"`
	ALPN           []string `yaml:"alpn,omitempty"`
	SkipCertVerify bool     `yaml:"skip-cert-verify"`
	UDP            bool     `yaml:"udp"`
}

func renderClashYAML(profile *Profile) ([]byte, error) {
	document := clashDocument{Proxies: make([]clashProxy, 0, len(profile.Proxies))}
	for _, proxy := range profile.Proxies {
		document.Proxies = append(document.Proxies, clashProxy{
			Name: proxy.Name, Type: strings.ToLower(string(proxy.Protocol)),
			Server: proxy.Host, Port: proxy.Port,
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
			SNI:      proxy.ServerName, ALPN: proxy.ALPN,
			SkipCertVerify: false, UDP: true,
		})
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		return nil, fmt.Errorf("subscription: encode clash yaml: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("subscription: close clash yaml: %w", err)
	}
	return buffer.Bytes(), nil
}

// secretFor returns the password or UUID field appropriate to the protocol.
func secretFor(protocol core.Protocol, secret string, password bool) string {
	if protocol == core.ProtocolTrojan && password {
		return secret
	}
	if protocol == core.ProtocolVLESS && !password {
		return secret
	}
	return ""
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		value = time.Now()
	}
	return value.UTC().Format(time.RFC3339)
}

func marshalJSON(value any) ([]byte, error) {
	content, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("subscription: encode json: %w", err)
	}
	return content, nil
}
