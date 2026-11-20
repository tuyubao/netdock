package subscription

import (
	"strings"
	"testing"
)

func validSubscriptionConfig() Config {
	return Config{
		Revision: 1, Title: " Team Subscription ", Description: " centrally managed ",
		DefaultPolicy: "group-main", ClashMixedPort: 7890, SurgeLogLevel: "info",
		ClientCards: []ClientCard{{Client: "clash", Enabled: true, Position: 4}, {Client: "surge", Enabled: true, Position: 9}},
		Groups: []PolicyGroup{
			{ID: "group-main", Name: " Main ", Type: GroupSelect, Position: 3, Members: []GroupMember{{Target: "group-auto", Position: 4}, {Target: "DIRECT", Position: 8}}},
			{ID: "group-auto", Name: "Auto", Type: GroupURLTest, Position: 8, TestURL: "https://www.gstatic.com/generate_204", IntervalSeconds: 300, Members: []GroupMember{{Target: "ALL_PROXIES", Position: 2}}},
		},
		Rules: []RoutingRule{
			{ID: "rule-domain", Enabled: true, Type: RuleDomainSuffix, Value: " Example.COM. ", Policy: "group-main", Position: 5},
			{ID: "rule-cidr", Enabled: true, Type: RuleIPCIDR, Value: "10.1.2.3/8", Policy: "DIRECT", NoResolve: true, Position: 12},
			{ID: "rule-agent", Enabled: true, Type: RuleUserAgent, Value: "*Telegram*", Policy: "group-main", Position: 13},
		},
	}
}

func TestNormalizeConfigCanonicalizesValuesWithoutMutatingInput(t *testing.T) {
	input := validSubscriptionConfig()
	originalDomain := input.Rules[0].Value
	got, problems := NormalizeAndValidateConfig(input)
	if len(problems) != 0 {
		t.Fatalf("validation problems = %+v", problems)
	}
	if got.Title != "Team Subscription" || got.Description != "centrally managed" || got.Groups[0].Name != "Main" {
		t.Fatalf("trimmed config = %+v", got)
	}
	if got.Rules[0].Value != "example.com" || got.Rules[1].Value != "10.0.0.0/8" {
		t.Fatalf("normalized rules = %+v", got.Rules)
	}
	for index, card := range got.ClientCards {
		if card.Position != index {
			t.Fatalf("client card positions = %+v", got.ClientCards)
		}
	}
	for index, group := range got.Groups {
		if group.Position != index {
			t.Fatalf("group positions = %+v", got.Groups)
		}
		for memberIndex, member := range group.Members {
			if member.Position != memberIndex {
				t.Fatalf("member positions = %+v", group.Members)
			}
		}
	}
	if input.Rules[0].Value != originalDomain || input.Groups[0].Name != " Main " {
		t.Fatalf("input was mutated: %+v", input)
	}
}

func TestValidateConfigRejectsInvalidStructures(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		path string
		code string
	}{
		{"empty title", func(c *Config) { c.Title = " " }, "title", "required"},
		{"bad port", func(c *Config) { c.ClashMixedPort = 0 }, "clash_mixed_port", "range"},
		{"bad log level", func(c *Config) { c.SurgeLogLevel = "debug" }, "surge_log_level", "enum"},
		{"no client", func(c *Config) {
			for i := range c.ClientCards {
				c.ClientCards[i].Enabled = false
			}
		}, "client_cards", "required"},
		{"unsupported client", func(c *Config) { c.ClientCards[0].Client = "quantumult" }, "client_cards[0].client", "enum"},
		{"duplicate client position", func(c *Config) { c.ClientCards[1].Position = c.ClientCards[0].Position }, "client_cards[1].position", "duplicate"},
		{"duplicate group id", func(c *Config) { c.Groups[1].ID = c.Groups[0].ID }, "groups[1].id", "duplicate"},
		{"duplicate group name", func(c *Config) { c.Groups[1].Name = c.Groups[0].Name }, "groups[1].name", "duplicate"},
		{"reserved group name", func(c *Config) { c.Groups[0].Name = "direct" }, "groups[0].name", "reserved"},
		{"empty group", func(c *Config) { c.Groups[0].Members = nil }, "groups[0].members", "required"},
		{"unsupported group type", func(c *Config) { c.Groups[0].Type = "relay" }, "groups[0].type", "enum"},
		{"select probe", func(c *Config) { c.Groups[0].TestURL = "https://example.com" }, "groups[0].test_url", "not_allowed"},
		{"bad probe scheme", func(c *Config) { c.Groups[1].TestURL = "http://example.com" }, "groups[1].test_url", "https"},
		{"bad interval", func(c *Config) { c.Groups[1].IntervalSeconds = 5 }, "groups[1].interval_seconds", "range"},
		{"dangling member", func(c *Config) { c.Groups[0].Members[0].Target = "missing" }, "groups[0].members[0].target", "reference"},
		{"direct cycle", func(c *Config) { c.Groups[0].Members[0].Target = "group-main" }, "groups", "cycle"},
		{"indirect cycle", func(c *Config) { c.Groups[1].Members[0].Target = "group-main" }, "groups", "cycle"},
		{"dangling default", func(c *Config) { c.DefaultPolicy = "missing" }, "default_policy", "reference"},
		{"duplicate rule id", func(c *Config) { c.Rules[1].ID = c.Rules[0].ID }, "rules[1].id", "duplicate"},
		{"unsupported rule", func(c *Config) { c.Rules[0].Type = "geosite" }, "rules[0].type", "enum"},
		{"bad domain", func(c *Config) { c.Rules[0].Value = "https://example.com/path" }, "rules[0].value", "domain"},
		{"bad cidr", func(c *Config) { c.Rules[1].Value = "10.0.0.1" }, "rules[1].value", "cidr"},
		{"bad geoip", func(c *Config) { c.Rules[0].Type = RuleGeoIP; c.Rules[0].Value = "C,N" }, "rules[0].value", "geoip"},
		{"wrong no resolve", func(c *Config) { c.Rules[0].NoResolve = true }, "rules[0].no_resolve", "not_allowed"},
		{"dangling rule policy", func(c *Config) { c.Rules[0].Policy = "missing" }, "rules[0].policy", "reference"},
		{"newline injection", func(c *Config) { c.Groups[0].Name = "Main\n[Rule]" }, "groups[0].name", "characters"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := validSubscriptionConfig()
			test.edit(&input)
			_, problems := NormalizeAndValidateConfig(input)
			if !hasFieldProblem(problems, test.path, test.code) {
				t.Fatalf("problems = %+v, want %s/%s", problems, test.path, test.code)
			}
		})
	}
}

func TestValidateConfigBoundsProblemCountAndSortsPaths(t *testing.T) {
	input := validSubscriptionConfig()
	input.Title = strings.Repeat("x", 121)
	input.Description = strings.Repeat("x", 1001)
	input.Rules = make([]RoutingRule, 300)
	_, problems := NormalizeAndValidateConfig(input)
	if len(problems) == 0 || len(problems) > 100 {
		t.Fatalf("problem count = %d", len(problems))
	}
	for index := 1; index < len(problems); index++ {
		if problems[index-1].Path > problems[index].Path {
			t.Fatalf("problems are not path-sorted: %+v", problems)
		}
	}
}

func hasFieldProblem(problems []FieldError, path, code string) bool {
	for _, problem := range problems {
		if problem.Path == path && problem.Code == code {
			return true
		}
	}
	return false
}
