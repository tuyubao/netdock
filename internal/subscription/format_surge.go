package subscription

import (
	"fmt"
	"strconv"
	"strings"

	"netdock/internal/core"
)

func renderManagedSurge(profile *Profile, cfg *Config) ([]byte, []string, error) {
	warnings := append([]string(nil), profile.Warnings...)
	var proxies []Proxy
	for _, proxy := range profile.Proxies {
		switch proxy.Protocol {
		case core.ProtocolTrojan:
			proxies = append(proxies, proxy)
		case core.ProtocolVLESS:
			warnings = append(warnings, "VLESS proxy "+proxy.Name+" is not emitted until Surge compatibility is verified")
		default:
			warnings = append(warnings, "unsupported Surge proxy "+proxy.Name+" was omitted")
		}
	}
	if len(proxies) == 0 {
		return nil, warnings, fmt.Errorf("subscription: no Surge-compatible proxies are available")
	}
	proxyNames := make([]string, 0, len(proxies))
	for _, proxy := range proxies {
		proxyNames = append(proxyNames, proxy.Name)
	}
	groupNames := groupNameMap(cfg)
	var out strings.Builder
	out.WriteString("[General]\nloglevel = ")
	out.WriteString(cfg.Surge.LogLevel)
	if len(cfg.Surge.DNSServers) > 0 {
		out.WriteString("\ndns-server = ")
		out.WriteString(strings.Join(cfg.Surge.DNSServers, ", "))
	}
	if len(cfg.Surge.SkipProxy) > 0 {
		out.WriteString("\nskip-proxy = ")
		out.WriteString(strings.Join(cfg.Surge.SkipProxy, ", "))
	}
	if cfg.Surge.IPv6 {
		out.WriteString("\nipv6 = true")
	}
	if cfg.Surge.ProxyTestURL != "" {
		out.WriteString("\nproxy-test-url = ")
		out.WriteString(cfg.Surge.ProxyTestURL)
	}
	if cfg.Surge.InternetTestURL != "" {
		out.WriteString("\ninternet-test-url = ")
		out.WriteString(cfg.Surge.InternetTestURL)
	}
	if cfg.Surge.TestTimeoutSeconds > 0 {
		out.WriteString("\ntest-timeout = ")
		out.WriteString(strconv.Itoa(cfg.Surge.TestTimeoutSeconds))
	}
	out.WriteString("\n\n[Proxy]\n")
	for _, proxy := range proxies {
		out.WriteString(proxy.Name)
		out.WriteString(" = trojan, ")
		out.WriteString(proxy.Host)
		out.WriteString(", ")
		out.WriteString(strconv.Itoa(int(proxy.Port)))
		out.WriteString(", password=")
		out.WriteString(surgeScalar(proxy.Secret))
		if proxy.ServerName != "" {
			out.WriteString(", sni=")
			out.WriteString(surgeScalar(proxy.ServerName))
		}
		out.WriteString(", skip-cert-verify=false\n")
	}
	out.WriteString("\n[Proxy Group]\n")
	for _, group := range cfg.Groups {
		members, err := resolveMembers(group.Members, groupNames, proxyNames)
		if err != nil {
			return nil, warnings, err
		}
		out.WriteString(group.Name)
		out.WriteString(" = ")
		out.WriteString(surgeGroupType(group.Type))
		for _, member := range members {
			out.WriteString(", ")
			out.WriteString(member)
		}
		if group.Type == GroupURLTest || group.Type == GroupFallback {
			out.WriteString(", url=")
			out.WriteString(surgeScalar(group.TestURL))
			out.WriteString(", interval=")
			out.WriteString(strconv.Itoa(group.IntervalSeconds))
		}
		if group.Surge.TimeoutSeconds > 0 {
			out.WriteString(", timeout=")
			out.WriteString(strconv.Itoa(group.Surge.TimeoutSeconds))
		}
		if group.Surge.EvaluateBeforeUse {
			out.WriteString(", evaluate-before-use=true")
		}
		if group.Surge.NoAlert {
			out.WriteString(", no-alert=true")
		}
		if group.Surge.Hidden {
			out.WriteString(", hidden=true")
		}
		if group.Surge.IconURL != "" {
			out.WriteString(", icon-url=")
			out.WriteString(surgeScalar(group.Surge.IconURL))
		}
		if group.Surge.Category != "" {
			out.WriteString(", category=")
			out.WriteString(surgeScalar(group.Surge.Category))
		}
		if group.Surge.UnderlyingProxy != "" {
			out.WriteString(", underlying-proxy=")
			out.WriteString(surgeScalar(group.Surge.UnderlyingProxy))
		}
		if group.Surge.Persistent {
			out.WriteString(", persistent=true")
		}
		out.WriteByte('\n')
	}
	out.WriteString("\n[Rule]\n")
	for _, rule := range cfg.Rules {
		if rule.Enabled {
			out.WriteString(renderRule(rule, groupNames))
			out.WriteByte('\n')
		}
	}
	out.WriteString("FINAL,")
	out.WriteString(resolvePolicy(cfg.DefaultPolicy, groupNames))
	out.WriteByte('\n')
	return []byte(out.String()), warnings, nil
}

func surgeGroupType(value GroupType) string {
	if value == GroupURLTest || value == GroupLoadBalance {
		return strings.ReplaceAll(string(value), "_", "-")
	}
	return string(value)
}

func surgeScalar(value string) string {
	if !strings.ContainsAny(value, " ,\"\\") {
		return value
	}
	return strconv.Quote(value)
}
