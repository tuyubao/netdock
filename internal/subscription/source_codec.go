package subscription

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const managedProxyMarker = "NETDOCK_MANAGED"

// SourceError describes an editable source problem without exposing generated credentials.
type SourceError struct {
	Line    int    `json:"line"`
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type editableGroup struct {
	ID              string    `yaml:"x-netdock-id"`
	Name            string    `yaml:"name"`
	Type            GroupType `yaml:"type"`
	Members         []string  `yaml:"proxies"`
	TestURL         string    `yaml:"url,omitempty"`
	IntervalSeconds int       `yaml:"interval,omitempty"`
}

type editableRule struct {
	ID        string   `yaml:"x-netdock-id"`
	Enabled   bool     `yaml:"enabled"`
	Type      RuleType `yaml:"type"`
	Value     string   `yaml:"value"`
	Policy    string   `yaml:"policy"`
	NoResolve bool     `yaml:"no-resolve,omitempty"`
}

type editableClash struct {
	MixedPort   uint16          `yaml:"mixed-port"`
	Proxies     any             `yaml:"proxies"`
	ProxyGroups []editableGroup `yaml:"proxy-groups"`
	Rules       []editableRule  `yaml:"rules"`
	FinalPolicy string          `yaml:"final-policy"`
}

// RenderEditableSource renders credential-free settings for the selected client.
func RenderEditableSource(cfg Config, format Format) ([]byte, error) {
	switch format {
	case FormatClash:
		doc := editableClash{MixedPort: cfg.ClashMixedPort, Proxies: managedProxyMarker, FinalPolicy: cfg.DefaultPolicy}
		for _, group := range cfg.Groups {
			item := editableGroup{ID: group.ID, Name: group.Name, Type: group.Type, TestURL: group.TestURL, IntervalSeconds: group.IntervalSeconds}
			for _, member := range group.Members {
				item.Members = append(item.Members, member.Target)
			}
			doc.ProxyGroups = append(doc.ProxyGroups, item)
		}
		for _, rule := range cfg.Rules {
			doc.Rules = append(doc.Rules, editableRule{ID: rule.ID, Enabled: rule.Enabled, Type: rule.Type, Value: rule.Value, Policy: rule.Policy, NoResolve: rule.NoResolve})
		}
		var out bytes.Buffer
		out.WriteString("# Proxy nodes and credentials are managed by NetDock.\n")
		encoder := yaml.NewEncoder(&out)
		encoder.SetIndent(2)
		if err := encoder.Encode(doc); err != nil {
			return nil, err
		}
		if err := encoder.Close(); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	case FormatSurge:
		var out strings.Builder
		fmt.Fprintf(&out, "[General]\nloglevel = %s\nfinal-policy = %s\n\n[Proxy]\n# %s\n\n[Proxy Group]\n", cfg.SurgeLogLevel, cfg.DefaultPolicy, managedProxyMarker)
		for _, group := range cfg.Groups {
			fmt.Fprintf(&out, "# netdock-id=%s\n%s = %s", group.ID, group.Name, surgeGroupType(group.Type))
			for _, member := range group.Members {
				fmt.Fprintf(&out, ", %s", member.Target)
			}
			if group.Type != GroupSelect {
				fmt.Fprintf(&out, ", url=%s, interval=%d", group.TestURL, group.IntervalSeconds)
			}
			out.WriteByte('\n')
		}
		out.WriteString("\n[Rule]\n")
		for _, rule := range cfg.Rules {
			fmt.Fprintf(&out, "# netdock-id=%s\n", rule.ID)
			if !rule.Enabled {
				out.WriteString("# disabled ")
			}
			out.WriteString(renderEditableSurgeRule(rule))
			out.WriteByte('\n')
		}
		return []byte(out.String()), nil
	default:
		return nil, ErrInvalidFormat
	}
}

// ParseEditableSource applies only credential-free fields to the canonical config.
func ParseEditableSource(current Config, format Format, source []byte) (Config, []SourceError) {
	switch format {
	case FormatClash:
		return parseEditableClash(current, source)
	case FormatSurge:
		return parseEditableSurge(current, source)
	default:
		return current, []SourceError{{Path: "format", Code: "enum", Message: "unsupported editable source format"}}
	}
}

func parseEditableClash(current Config, source []byte) (Config, []SourceError) {
	var doc editableClash
	if err := yaml.Unmarshal(source, &doc); err != nil {
		return current, []SourceError{{Line: yamlErrorLine(err), Path: "source", Code: "syntax", Message: err.Error()}}
	}
	if marker, ok := doc.Proxies.(string); !ok || marker != managedProxyMarker {
		return current, []SourceError{{Path: "proxies", Code: "managed", Message: "proxy nodes and credentials are managed by NetDock"}}
	}
	next := current
	next.ClashMixedPort = doc.MixedPort
	next.DefaultPolicy = doc.FinalPolicy
	next.Groups = groupsFromEditable(current.Groups, doc.ProxyGroups)
	next.Rules = rulesFromEditable(current.Rules, doc.Rules)
	return validateEditableResult(current, next)
}

func groupsFromEditable(current []PolicyGroup, source []editableGroup) []PolicyGroup {
	out := make([]PolicyGroup, 0, len(source))
	for index, item := range source {
		id := strings.TrimSpace(item.ID)
		if id == "" && index < len(current) {
			id = current[index].ID
		}
		if id == "" {
			id = fmt.Sprintf("source-group-%d", index+1)
		}
		group := PolicyGroup{ID: id, Name: item.Name, Type: item.Type, Position: index, TestURL: item.TestURL, IntervalSeconds: item.IntervalSeconds}
		for memberIndex, target := range item.Members {
			group.Members = append(group.Members, GroupMember{Target: strings.TrimSpace(target), Position: memberIndex})
		}
		out = append(out, group)
	}
	return out
}

func rulesFromEditable(current []RoutingRule, source []editableRule) []RoutingRule {
	out := make([]RoutingRule, 0, len(source))
	for index, item := range source {
		id := strings.TrimSpace(item.ID)
		if id == "" && index < len(current) {
			id = current[index].ID
		}
		if id == "" {
			id = fmt.Sprintf("source-rule-%d", index+1)
		}
		out = append(out, RoutingRule{ID: id, Enabled: item.Enabled, Type: item.Type, Value: item.Value, Policy: item.Policy, NoResolve: item.NoResolve, Position: index})
	}
	return out
}

func validateEditableResult(current, next Config) (Config, []SourceError) {
	normalized, problems := NormalizeAndValidateConfig(next)
	if len(problems) == 0 {
		return normalized, nil
	}
	out := make([]SourceError, 0, len(problems))
	for _, problem := range problems {
		out = append(out, SourceError{Path: problem.Path, Code: problem.Code, Message: problem.Message})
	}
	return current, out
}

var yamlLinePattern = regexp.MustCompile(`line ([0-9]+)`)

func yamlErrorLine(err error) int {
	match := yamlLinePattern.FindStringSubmatch(err.Error())
	if len(match) != 2 {
		return 0
	}
	line, _ := strconv.Atoi(match[1])
	return line
}

func renderEditableSurgeRule(rule RoutingRule) string {
	types := map[RuleType]string{RuleDomain: "DOMAIN", RuleDomainSuffix: "DOMAIN-SUFFIX", RuleDomainKeyword: "DOMAIN-KEYWORD", RuleIPCIDR: "IP-CIDR", RuleIPCIDR6: "IP-CIDR6", RuleGeoIP: "GEOIP"}
	out := types[rule.Type] + "," + rule.Value + "," + rule.Policy
	if rule.NoResolve {
		out += ",no-resolve"
	}
	return out
}

func parseEditableSurge(current Config, source []byte) (Config, []SourceError) {
	next := current
	next.Groups, next.Rules = nil, nil
	section, pendingID := "", ""
	scanner := bufio.NewScanner(bytes.NewReader(source))
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "[") {
			if !strings.HasSuffix(raw, "]") {
				return current, syntaxSourceError(lineNumber, "invalid section header")
			}
			section = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
			pendingID = ""
			continue
		}
		if strings.HasPrefix(raw, "# netdock-id=") {
			pendingID = strings.TrimSpace(strings.TrimPrefix(raw, "# netdock-id="))
			continue
		}
		if section == "Proxy" {
			if raw != "# "+managedProxyMarker && !strings.HasPrefix(raw, "#") {
				return current, []SourceError{{Line: lineNumber, Path: "proxy", Code: "managed", Message: "proxy nodes and credentials are managed by NetDock"}}
			}
			continue
		}
		if strings.HasPrefix(raw, "#") && !strings.HasPrefix(raw, "# disabled ") {
			continue
		}
		switch section {
		case "General":
			key, value, ok := splitAssignment(raw)
			if !ok {
				return current, syntaxSourceError(lineNumber, "invalid General setting")
			}
			switch key {
			case "loglevel":
				next.SurgeLogLevel = value
			case "final-policy":
				next.DefaultPolicy = value
			}
		case "Proxy Group":
			name, value, ok := splitAssignment(raw)
			if !ok {
				return current, syntaxSourceError(lineNumber, "invalid proxy group")
			}
			parts := splitCSV(value)
			if len(parts) < 2 {
				return current, syntaxSourceError(lineNumber, "proxy group requires a type and member")
			}
			id := pendingID
			if id == "" && len(next.Groups) < len(current.Groups) {
				id = current.Groups[len(next.Groups)].ID
			}
			if id == "" {
				id = fmt.Sprintf("source-group-%d", len(next.Groups)+1)
			}
			group := PolicyGroup{ID: id, Name: name, Type: parseSurgeGroupType(parts[0]), Position: len(next.Groups)}
			for _, part := range parts[1:] {
				if strings.HasPrefix(part, "url=") {
					group.TestURL = strings.TrimPrefix(part, "url=")
				} else if strings.HasPrefix(part, "interval=") {
					group.IntervalSeconds, _ = strconv.Atoi(strings.TrimPrefix(part, "interval="))
				} else {
					group.Members = append(group.Members, GroupMember{Target: part, Position: len(group.Members)})
				}
			}
			next.Groups = append(next.Groups, group)
			pendingID = ""
		case "Rule":
			enabled := true
			if strings.HasPrefix(raw, "# disabled ") {
				enabled = false
				raw = strings.TrimPrefix(raw, "# disabled ")
			}
			parts := splitCSV(raw)
			if len(parts) < 3 {
				return current, syntaxSourceError(lineNumber, "rule requires type, value, and policy")
			}
			id := pendingID
			if id == "" && len(next.Rules) < len(current.Rules) {
				id = current.Rules[len(next.Rules)].ID
			}
			if id == "" {
				id = fmt.Sprintf("source-rule-%d", len(next.Rules)+1)
			}
			ruleType, ok := parseSurgeRuleType(parts[0])
			if !ok {
				return current, []SourceError{{Line: lineNumber, Path: "rules", Code: "enum", Message: "unsupported rule type"}}
			}
			next.Rules = append(next.Rules, RoutingRule{ID: id, Enabled: enabled, Type: ruleType, Value: parts[1], Policy: parts[2], NoResolve: len(parts) > 3 && parts[3] == "no-resolve", Position: len(next.Rules)})
			pendingID = ""
		default:
			return current, syntaxSourceError(lineNumber, "setting appears outside a supported section")
		}
	}
	if err := scanner.Err(); err != nil {
		return current, []SourceError{{Path: "source", Code: "syntax", Message: err.Error()}}
	}
	return validateEditableResult(current, next)
}

func splitAssignment(value string) (string, string, bool) {
	parts := strings.SplitN(value, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), true
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}
func parseSurgeGroupType(value string) GroupType {
	if value == "url-test" {
		return GroupURLTest
	}
	return GroupType(value)
}
func parseSurgeRuleType(value string) (RuleType, bool) {
	types := map[string]RuleType{"DOMAIN": RuleDomain, "DOMAIN-SUFFIX": RuleDomainSuffix, "DOMAIN-KEYWORD": RuleDomainKeyword, "IP-CIDR": RuleIPCIDR, "IP-CIDR6": RuleIPCIDR6, "GEOIP": RuleGeoIP}
	result, ok := types[value]
	return result, ok
}
func syntaxSourceError(line int, message string) []SourceError {
	return []SourceError{{Line: line, Path: "source", Code: "syntax", Message: message}}
}
