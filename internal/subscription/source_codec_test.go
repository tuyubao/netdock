package subscription

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEditableSourceClashRoundTripPreservesStableIDs(t *testing.T) {
	current, problems := NormalizeAndValidateConfig(validSubscriptionConfig())
	if len(problems) != 0 {
		t.Fatalf("fixture: %+v", problems)
	}
	source, err := RenderEditableSource(current, FormatClash)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "password") || !strings.Contains(string(source), "proxies: NETDOCK_MANAGED") {
		t.Fatalf("unsafe Clash source:\n%s", source)
	}
	if strings.Contains(string(source), "netdock-id") {
		t.Fatalf("Clash source exposes internal IDs:\n%s", source)
	}
	if strings.Contains(string(source), "group-main") || strings.Contains(string(source), "group-auto") {
		t.Fatalf("Clash source exposes internal group references:\n%s", source)
	}
	for _, want := range []string{"final-policy: Main", "- Auto", "policy: Main"} {
		if !strings.Contains(string(source), want) {
			t.Fatalf("Clash source missing display-name reference %q:\n%s", want, source)
		}
	}
	edited := strings.Replace(string(source), "mixed-port: 7890", "mixed-port: 7891", 1)
	edited = strings.Replace(edited, "name: Main", "name: Primary", 1)
	next, sourceProblems := ParseEditableSource(current, FormatClash, []byte(edited))
	if len(sourceProblems) != 0 {
		t.Fatalf("parse problems: %+v", sourceProblems)
	}
	if next.ClashMixedPort != 7891 || next.Groups[0].ID != "group-main" || next.Groups[0].Name != "Primary" {
		t.Fatalf("round trip = %+v", next)
	}
}

func TestEditableSourceSurgeRoundTripPreservesStableIDs(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	source, err := RenderEditableSource(current, FormatSurge)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "password=") || !strings.Contains(string(source), "[Proxy]\n# NETDOCK_MANAGED") {
		t.Fatalf("unsafe Surge source:\n%s", source)
	}
	if strings.Contains(string(source), "netdock-id") {
		t.Fatalf("Surge source exposes internal IDs:\n%s", source)
	}
	if strings.Contains(string(source), "group-main") || strings.Contains(string(source), "group-auto") {
		t.Fatalf("Surge source exposes internal group references:\n%s", source)
	}
	for _, want := range []string{"final-policy = Main", "Main = select, Auto, DIRECT", "DOMAIN-SUFFIX,example.com,Main"} {
		if !strings.Contains(string(source), want) {
			t.Fatalf("Surge source missing display-name reference %q:\n%s", want, source)
		}
	}
	edited := strings.Replace(string(source), "loglevel = info", "loglevel = warning", 1)
	next, sourceProblems := ParseEditableSource(current, FormatSurge, []byte(edited))
	if len(sourceProblems) != 0 {
		t.Fatalf("parse problems: %+v", sourceProblems)
	}
	if next.SurgeLogLevel != "warning" || next.Groups[0].ID != "group-main" || next.Rules[0].ID != "rule-domain" {
		t.Fatalf("round trip = %+v", next)
	}
}

func TestEditableSourceRejectsManagedProxyEdits(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	tests := []struct {
		format Format
		source string
	}{
		{FormatClash, "mixed-port: 7890\nproxies:\n  - name: stolen\n"},
		{FormatSurge, "[General]\nloglevel = info\n[Proxy]\nstolen = trojan, example.com, 443\n"},
	}
	for _, test := range tests {
		_, problems := ParseEditableSource(current, test.format, []byte(test.source))
		if !hasSourceProblem(problems, "managed") {
			t.Fatalf("%s problems = %+v", test.format, problems)
		}
	}
}

func TestEditableSourceRejectsSharedRuleEdits(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	for _, format := range []Format{FormatClash, FormatSurge} {
		source, err := RenderEditableSource(current, format)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(source), "example.com", "changed.example", 1)
		_, problems := ParseEditableSource(current, format, []byte(edited))
		if !hasSourceProblem(problems, "shared_rules") {
			t.Fatalf("%s rule edit problems = %+v", format, problems)
		}
	}
}

func TestEditableSourceRejectsDuplicateGroupNames(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	source, _ := RenderEditableSource(current, FormatClash)
	edited := strings.Replace(string(source), "name: Auto", "name: Main", 1)
	_, problems := ParseEditableSource(current, FormatClash, []byte(edited))
	if !hasSourceProblem(problems, "duplicate") {
		t.Fatalf("problems = %+v", problems)
	}
}

func TestEditableSourceReportsSyntaxLine(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	_, problems := ParseEditableSource(current, FormatClash, []byte("mixed-port: [\n"))
	if len(problems) == 0 || problems[0].Line != 1 || problems[0].Code != "syntax" {
		t.Fatalf("problems = %+v", problems)
	}
}

func TestEditableSourceRejectsUnknownAndIncompleteDocuments(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	tests := []struct {
		format Format
		source string
	}{
		{FormatClash, "mixed-port: 7890\nproxies: NETDOCK_MANAGED\nunknown-secret: value\n"},
		{FormatClash, "mixed-port: 7890\nproxies: NETDOCK_MANAGED\n---\nproxies: NETDOCK_MANAGED\n"},
		{FormatClash, "mixed-port: 7890\nproxies: NETDOCK_MANAGED\nfinal-policy: DIRECT\n"},
		{FormatSurge, "[General]\nunknown = value\n[Proxy]\n# NETDOCK_MANAGED\n[Proxy Group]\n[Rule]\n"},
		{FormatSurge, "[General]\nloglevel = info\nfinal-policy = DIRECT\n[Proxy Group]\n[Rule]\n"},
		{FormatSurge, "[General]\nloglevel = info\nfinal-policy = DIRECT\n[Proxy]\n# NETDOCK_MANAGED\n[Proxy Group]\n[Rule]\nDOMAIN,example.com,DIRECT,unsupported\n"},
	}
	for _, test := range tests {
		_, problems := ParseEditableSource(current, test.format, []byte(test.source))
		if len(problems) == 0 || problems[0].Line == 0 {
			t.Fatalf("%s accepted invalid source or omitted line: %+v", test.format, problems)
		}
	}
}

func TestEditableSourceDoesNotEchoMalformedSecrets(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	_, problems := ParseEditableSource(current, FormatClash, []byte("mixed-port: [TOP_SECRET\n"))
	if len(problems) == 0 || strings.Contains(problems[0].Message, "TOP_SECRET") {
		t.Fatalf("unsafe problems = %+v", problems)
	}
}

func TestEditableSourceNewRowsGetNewStableIDs(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	source, _ := RenderEditableSource(current, FormatClash)
	edited := strings.Replace(string(source), "proxy-groups:\n", "proxy-groups:\n  - name: Inserted\n    type: select\n    proxies: [DIRECT]\n", 1)
	next, problems := ParseEditableSource(current, FormatClash, []byte(edited))
	if len(problems) != 0 || next.Groups[0].ID == current.Groups[0].ID || next.Groups[1].ID != current.Groups[0].ID {
		t.Fatalf("next=%+v problems=%+v", next.Groups, problems)
	}
}

func TestEditableSourceClashGroupReorderPreservesIDsByName(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	source, _ := RenderEditableSource(current, FormatClash)
	var doc editableClash
	if err := yaml.Unmarshal(source, &doc); err != nil {
		t.Fatal(err)
	}
	doc.ProxyGroups[0], doc.ProxyGroups[1] = doc.ProxyGroups[1], doc.ProxyGroups[0]
	edited, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	next, problems := ParseEditableSource(current, FormatClash, edited)
	if len(problems) != 0 || next.Groups[0].ID != "group-auto" || next.Groups[1].ID != "group-main" {
		t.Fatalf("next=%+v problems=%+v", next.Groups, problems)
	}
}

func TestEditableSourceAcceptsLegacyIDMetadata(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	clashSource, _ := RenderEditableSource(current, FormatClash)
	clashSource = bytes.Replace(clashSource, []byte("  - name: Main"), []byte("  - x-netdock-id: group-main\n    name: Main"), 1)
	if _, problems := ParseEditableSource(current, FormatClash, clashSource); len(problems) != 0 {
		t.Fatalf("legacy Clash problems=%+v", problems)
	}
	surgeSource, _ := RenderEditableSource(current, FormatSurge)
	surgeSource = bytes.Replace(surgeSource, []byte("Main ="), []byte("# netdock-id=group-main\nPrimary ="), 1)
	surgeSource = bytes.Replace(surgeSource, []byte("DOMAIN-SUFFIX,example.com,Main"), []byte("# netdock-id=stale-rule-id\nDOMAIN-SUFFIX,example.com,group-main"), 1)
	next, problems := ParseEditableSource(current, FormatSurge, surgeSource)
	if len(problems) != 0 || next.Groups[0].ID != "group-main" || next.Groups[0].Name != "Primary" || next.Rules[0].ID != "rule-domain" {
		t.Fatalf("legacy Surge next=%+v rules=%+v problems=%+v", next.Groups, next.Rules, problems)
	}
}

func TestEditableSourceClashResolvesNewGroupReferencesByName(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	source, _ := RenderEditableSource(current, FormatClash)
	var doc editableClash
	if err := yaml.Unmarshal(source, &doc); err != nil {
		t.Fatal(err)
	}
	doc.ProxyGroups = append(doc.ProxyGroups, editableGroup{Name: "Streaming", Type: GroupSelect, Members: []string{"DIRECT"}})
	doc.ProxyGroups[0].Members[0] = "Streaming"
	edited, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	next, problems := ParseEditableSource(current, FormatClash, edited)
	if len(problems) != 0 || next.Groups[0].Members[0].Target != next.Groups[2].ID {
		t.Fatalf("next=%+v problems=%+v", next.Groups, problems)
	}
}

func TestEditableSourceSurgeRoundTripsCommaURLAndHashGroupName(t *testing.T) {
	current, _ := NormalizeAndValidateConfig(validSubscriptionConfig())
	current.Groups[0].Name = "#Primary"
	current.Groups[0].Type = GroupURLTest
	current.Groups[0].TestURL = "https://example.com/probe,a"
	current.Groups[0].IntervalSeconds = 300
	source, err := RenderEditableSource(current, FormatSurge)
	if err != nil {
		t.Fatal(err)
	}
	next, problems := ParseEditableSource(current, FormatSurge, source)
	if len(problems) != 0 || next.Groups[0].Name != "#Primary" || next.Groups[0].TestURL != current.Groups[0].TestURL {
		t.Fatalf("source=%s next=%+v problems=%+v", source, next.Groups, problems)
	}
}

func hasSourceProblem(problems []SourceError, code string) bool {
	for _, problem := range problems {
		if problem.Code == code {
			return true
		}
	}
	return false
}
