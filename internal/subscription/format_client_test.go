package subscription

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"netdock/internal/core"
)

func rendererProfile() *Profile {
	return &Profile{DisplayName: "alice", GeneratedAt: time.Unix(0, 0), Proxies: []Proxy{
		{Name: "edge", Protocol: core.ProtocolTrojan, Host: "edge.example.com", Port: 443, ServerName: "edge.example.com", ALPN: []string{"h2"}, Secret: "secret"},
		{Name: "edge", Protocol: core.ProtocolVLESS, Host: "vless.example.com", Port: 8443, ServerName: "vless.example.com", Secret: "b831381d-6324-4d53-ad4f-8cda48b30811"},
	}}
}

func rendererConfig() Config {
	return Config{
		Title: "NetDock Subscription", DefaultPolicy: "group-auto", ClashMixedPort: 7890, SurgeLogLevel: "info",
		Clash: defaultClashOptions(), Surge: defaultSurgeOptions(),
		ClientCards: []ClientCard{{Client: "clash", Enabled: true, Position: 0}},
		Groups:      []PolicyGroup{{ID: "group-auto", Name: "AUTO", Type: GroupSelect, Position: 0, Members: []GroupMember{{Target: "ALL_PROXIES", Position: 0}, {Target: "DIRECT", Position: 1}}}},
		Rules: []RoutingRule{
			{ID: "domain", Enabled: true, Type: RuleDomain, Value: "api.example.com", Policy: "group-auto", Position: 0},
			{ID: "suffix", Enabled: true, Type: RuleDomainSuffix, Value: "example.com", Policy: "group-auto", Position: 1},
			{ID: "keyword", Enabled: true, Type: RuleDomainKeyword, Value: "example", Policy: "REJECT", Position: 2},
			{ID: "cidr", Enabled: true, Type: RuleIPCIDR, Value: "10.0.0.0/8", Policy: "DIRECT", NoResolve: true, Position: 3},
			{ID: "cidr6", Enabled: true, Type: RuleIPCIDR6, Value: "2001:db8::/32", Policy: "DIRECT", NoResolve: true, Position: 4},
			{ID: "geoip", Enabled: true, Type: RuleGeoIP, Value: "CN", Policy: "DIRECT", NoResolve: true, Position: 5},
		},
	}
}

func TestRenderClientEmitsOfficialSettingsAndSharedRules(t *testing.T) {
	cfg := rendererConfig()
	cfg.Clash.AllowLAN = true
	cfg.Clash.IPv6 = true
	cfg.Clash.DNS.RespectRules = true
	cfg.Surge.DNSServers = []string{"system", "1.1.1.1"}
	cfg.Surge.ProxyTestURL = "https://proxy.example/"
	cfg.Rules = append(cfg.Rules, RoutingRule{ID: "agent", Enabled: true, Type: RuleUserAgent, Value: "*Telegram*", Policy: "group-auto", Position: len(cfg.Rules)})

	clash, clashWarnings, err := RenderClient(rendererProfile(), &cfg, FormatClash)
	if err != nil || !strings.Contains(string(clash), "allow-lan: true") || !strings.Contains(string(clash), "respect-rules: true") || strings.Contains(string(clash), "USER-AGENT") {
		t.Fatalf("Clash settings invalid: warnings=%v err=%v\n%s", clashWarnings, err, clash)
	}
	if len(clashWarnings) != 1 || !strings.Contains(clashWarnings[0], "USER-AGENT") {
		t.Fatalf("Clash compatibility warnings=%v", clashWarnings)
	}
	surge, _, err := RenderClient(rendererProfile(), &cfg, FormatSurge)
	if err != nil || !strings.Contains(string(surge), "dns-server = system, 1.1.1.1") || !strings.Contains(string(surge), "proxy-test-url = https://proxy.example/") || !strings.Contains(string(surge), "USER-AGENT,*Telegram*,AUTO") {
		t.Fatalf("Surge settings missing: %v\n%s", err, surge)
	}
	singbox, _, err := RenderClient(rendererProfile(), &cfg, FormatSingBox)
	if err != nil || !strings.Contains(string(singbox), `"route"`) || !strings.Contains(string(singbox), `"domain_suffix"`) || strings.Contains(string(singbox), `"outbound":"AUTO"},{"outbound"`) {
		t.Fatalf("sing-box shared rules missing: %v\n%s", err, singbox)
	}
	netdock, _, err := RenderClient(rendererProfile(), &cfg, FormatNetDock)
	if err != nil || !strings.Contains(string(netdock), `"routing_rules"`) || !strings.Contains(string(netdock), `"domain_suffix"`) {
		t.Fatalf("NetDock shared rules missing: %v\n%s", err, netdock)
	}
}

func TestParseFormatAcceptsSurge(t *testing.T) {
	got, err := ParseFormat("surge")
	if err != nil || got != FormatSurge || got.ContentType() != "text/plain; charset=utf-8" {
		t.Fatalf("ParseFormat(surge) = %q, %v, content-type %q", got, err, got.ContentType())
	}
}

func TestRenderV2RaySubscriptionEncodesShareLinks(t *testing.T) {
	content, err := Render(rendererProfile(), FormatV2Ray)
	if err != nil {
		t.Fatalf("render V2Ray: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(string(content))
	if err != nil {
		t.Fatalf("decode V2Ray subscription: %v", err)
	}
	text := string(decoded)
	if !strings.Contains(text, "trojan://") || !strings.Contains(text, "vless://") {
		t.Fatalf("V2Ray subscription does not contain share links: %s", text)
	}
	parsed, err := ParseFormat("v2ray")
	if err != nil || parsed != FormatV2Ray || parsed.ContentType() != "text/plain; charset=utf-8" {
		t.Fatalf("ParseFormat(v2ray)=%q err=%v content-type=%q", parsed, err, parsed.ContentType())
	}
}

func TestRenderCompleteClashMatchesGolden(t *testing.T) {
	content, warnings, err := RenderClient(rendererProfile(), ptr(rendererConfig()), FormatClash)
	if err != nil {
		t.Fatalf("render Clash: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("Clash warnings = %v", warnings)
	}
	want, err := os.ReadFile("testdata/clash_complete.golden.yaml")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if string(content) != string(want) {
		t.Fatalf("Clash output:\n%s\nwant:\n%s", content, want)
	}
}

func TestRenderCompleteSurgeMatchesGoldenAndWarnsForVLESS(t *testing.T) {
	content, warnings, err := RenderClient(rendererProfile(), ptr(rendererConfig()), FormatSurge)
	if err != nil {
		t.Fatalf("render Surge: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "VLESS") || strings.Contains(string(content), "vless.example.com") {
		t.Fatalf("Surge warnings=%v content=%s", warnings, content)
	}
	want, err := os.ReadFile("testdata/surge_complete.golden.conf")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if string(content) != string(want) {
		t.Fatalf("Surge output:\n%s\nwant:\n%s", content, want)
	}
}

func TestRenderClientRejectsUnsafeOrUnusableInputs(t *testing.T) {
	t.Run("unsafe group name", func(t *testing.T) {
		cfg := rendererConfig()
		cfg.Groups[0].Name = "AUTO\n[Rule]"
		if _, _, err := RenderClient(rendererProfile(), &cfg, FormatSurge); err == nil {
			t.Fatal("unsafe group name was accepted")
		}
	})
	t.Run("no proxies", func(t *testing.T) {
		if _, _, err := RenderClient(&Profile{}, ptr(rendererConfig()), FormatClash); err == nil {
			t.Fatal("empty profile was accepted")
		}
	})
	t.Run("no Surge-compatible proxies", func(t *testing.T) {
		profile := &Profile{Proxies: []Proxy{{Name: "vless", Protocol: core.ProtocolVLESS, Host: "vless.example.com", Port: 443, Secret: "uuid"}}}
		if _, _, err := RenderClient(profile, ptr(rendererConfig()), FormatSurge); err == nil {
			t.Fatal("Surge config without a usable proxy was accepted")
		}
	})
}

func TestRenderClientDisambiguatesProxyNamesFromPolicyGroups(t *testing.T) {
	cfg := rendererConfig()
	profile := rendererProfile()
	profile.Proxies[0].Name = "AUTO"
	content, _, err := RenderClient(profile, &cfg, FormatClash)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "name: AUTO (proxy)") {
		t.Fatalf("proxy name was not disambiguated:\n%s", content)
	}
}
