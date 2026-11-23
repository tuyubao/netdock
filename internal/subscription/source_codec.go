package subscription

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/url"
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
	ID                string    `yaml:"x-netdock-id,omitempty"`
	Name              string    `yaml:"name"`
	Type              GroupType `yaml:"type"`
	Members           []string  `yaml:"proxies"`
	TestURL           string    `yaml:"url,omitempty"`
	IntervalSeconds   int       `yaml:"interval,omitempty"`
	Lazy              bool      `yaml:"lazy,omitempty"`
	Timeout           int       `yaml:"timeout,omitempty"`
	MaxFailedTimes    int       `yaml:"max-failed-times,omitempty"`
	DefaultSelected   string    `yaml:"default-selected,omitempty"`
	IncludeAllProxies bool      `yaml:"include-all-proxies,omitempty"`
	Filter            string    `yaml:"filter,omitempty"`
	ExcludeFilter     string    `yaml:"exclude-filter,omitempty"`
	ExpectedStatus    string    `yaml:"expected-status,omitempty"`
	DisableUDP        bool      `yaml:"disable-udp,omitempty"`
	Hidden            bool      `yaml:"hidden,omitempty"`
	Strategy          string    `yaml:"strategy,omitempty"`
}

type editableRule struct {
	ID        string   `yaml:"x-netdock-id,omitempty"`
	Enabled   bool     `yaml:"enabled"`
	Type      RuleType `yaml:"type"`
	Value     string   `yaml:"value"`
	Policy    string   `yaml:"policy"`
	NoResolve bool     `yaml:"no-resolve,omitempty"`
}

type editableClash struct {
	MixedPort   uint16          `yaml:"mixed-port"`
	Mode        string          `yaml:"mode"`
	LogLevel    string          `yaml:"log-level"`
	IPv6        bool            `yaml:"ipv6"`
	AllowLAN    bool            `yaml:"allow-lan"`
	BindAddress string          `yaml:"bind-address"`
	DNS         managedClashDNS `yaml:"dns"`
	Proxies     any             `yaml:"proxies"`
	ProxyGroups []editableGroup `yaml:"proxy-groups"`
	Rules       []editableRule  `yaml:"rules"`
	FinalPolicy string          `yaml:"final-policy"`
}

// RenderEditableSource renders credential-free settings for the selected client.
func RenderEditableSource(cfg Config, format Format) ([]byte, error) {
	switch format {
	case FormatClash:
		doc := editableClash{MixedPort: cfg.ClashMixedPort, Mode: cfg.Clash.Mode, LogLevel: cfg.Clash.LogLevel,
			IPv6: cfg.Clash.IPv6, AllowLAN: cfg.Clash.AllowLAN, BindAddress: cfg.Clash.BindAddress,
			DNS: managedClashDNS{Enable: cfg.Clash.DNS.Enabled, IPv6: cfg.Clash.DNS.IPv6, EnhancedMode: cfg.Clash.DNS.EnhancedMode,
				Nameservers: cfg.Clash.DNS.Nameservers, Fallback: cfg.Clash.DNS.FallbackNameservers,
				DefaultNameservers: cfg.Clash.DNS.DefaultNameservers, ProxyNameservers: cfg.Clash.DNS.ProxyNameservers,
				FakeIPRange: cfg.Clash.DNS.FakeIPRange, FakeIPFilter: cfg.Clash.DNS.FakeIPFilter, RespectRules: cfg.Clash.DNS.RespectRules},
			Proxies: managedProxyMarker, FinalPolicy: displayGroupReference(cfg.DefaultPolicy, cfg.Groups)}
		for _, group := range cfg.Groups {
			item := editableGroup{Name: group.Name, Type: group.Type, TestURL: group.TestURL, IntervalSeconds: group.IntervalSeconds,
				Lazy: group.Clash.Lazy, Timeout: group.Clash.TimeoutMs, MaxFailedTimes: group.Clash.MaxFailedTimes,
				DefaultSelected: group.Clash.DefaultSelected, IncludeAllProxies: group.Clash.IncludeAllProxies,
				Filter: group.Clash.Filter, ExcludeFilter: group.Clash.ExcludeFilter, ExpectedStatus: group.Clash.ExpectedStatus,
				DisableUDP: group.Clash.DisableUDP, Hidden: group.Clash.Hidden, Strategy: group.Clash.Strategy}
			for _, member := range group.Members {
				item.Members = append(item.Members, displayGroupReference(member.Target, cfg.Groups))
			}
			doc.ProxyGroups = append(doc.ProxyGroups, item)
		}
		for _, rule := range cfg.Rules {
			doc.Rules = append(doc.Rules, editableRule{Enabled: rule.Enabled, Type: rule.Type, Value: rule.Value, Policy: displayGroupReference(rule.Policy, cfg.Groups), NoResolve: rule.NoResolve})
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
		fmt.Fprintf(&out, "[General]\nloglevel = %s\nfinal-policy = %s\n", cfg.Surge.LogLevel, displayGroupReference(cfg.DefaultPolicy, cfg.Groups))
		if len(cfg.Surge.DNSServers) > 0 {
			fmt.Fprintf(&out, "dns-server = %s\n", strings.Join(cfg.Surge.DNSServers, ", "))
		}
		if len(cfg.Surge.SkipProxy) > 0 {
			fmt.Fprintf(&out, "skip-proxy = %s\n", strings.Join(cfg.Surge.SkipProxy, ", "))
		}
		if cfg.Surge.IPv6 {
			out.WriteString("ipv6 = true\n")
		}
		if cfg.Surge.ProxyTestURL != "" {
			fmt.Fprintf(&out, "proxy-test-url = %s\n", cfg.Surge.ProxyTestURL)
		}
		if cfg.Surge.InternetTestURL != "" {
			fmt.Fprintf(&out, "internet-test-url = %s\n", cfg.Surge.InternetTestURL)
		}
		fmt.Fprintf(&out, "test-timeout = %d\n\n[Proxy]\n# %s\n\n[Proxy Group]\n", cfg.Surge.TestTimeoutSeconds, managedProxyMarker)
		for _, group := range cfg.Groups {
			fmt.Fprintf(&out, "%s = %s", group.Name, surgeGroupType(group.Type))
			for _, member := range group.Members {
				fmt.Fprintf(&out, ", %s", displayGroupReference(member.Target, cfg.Groups))
			}
			if group.Type != GroupSelect {
				fmt.Fprintf(&out, ", url=%s, interval=%d", url.QueryEscape(group.TestURL), group.IntervalSeconds)
			}
			if group.Surge.TimeoutSeconds > 0 {
				fmt.Fprintf(&out, ", timeout=%d", group.Surge.TimeoutSeconds)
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
			if group.Surge.Category != "" {
				fmt.Fprintf(&out, ", category=%s", group.Surge.Category)
			}
			if group.Surge.UnderlyingProxy != "" {
				fmt.Fprintf(&out, ", underlying-proxy=%s", group.Surge.UnderlyingProxy)
			}
			if group.Surge.Persistent {
				out.WriteString(", persistent=true")
			}
			out.WriteByte('\n')
		}
		out.WriteString("\n[Rule]\n")
		for _, rule := range cfg.Rules {
			if !rule.Enabled {
				out.WriteString("# disabled ")
			}
			out.WriteString(renderEditableSurgeRule(rule, cfg.Groups))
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
	decoder := yaml.NewDecoder(bytes.NewReader(source))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		return current, []SourceError{{Line: yamlErrorLine(err), Path: "source", Code: "syntax", Message: "invalid or unsupported YAML configuration"}}
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		line := yamlErrorLine(err)
		if line == 0 {
			line = 1
		}
		return current, []SourceError{{Line: line, Path: "source", Code: "syntax", Message: "only one YAML document is allowed"}}
	}
	if marker, ok := doc.Proxies.(string); !ok || marker != managedProxyMarker {
		line := yamlKeyLine(source, "proxies")
		if line == 0 {
			line = 1
		}
		return current, []SourceError{{Line: line, Path: "proxies", Code: "managed", Message: "proxy nodes and credentials are managed by NetDock"}}
	}
	for _, key := range []string{"mixed-port", "proxy-groups", "rules", "final-policy"} {
		if !yamlHasRootKey(source, key) {
			return current, []SourceError{{Line: 1, Path: key, Code: "required", Message: "required editable section is missing"}}
		}
	}
	next := current
	next.ClashMixedPort = doc.MixedPort
	next.Clash = ClashOptions{Mode: doc.Mode, LogLevel: doc.LogLevel, IPv6: doc.IPv6, AllowLAN: doc.AllowLAN, BindAddress: doc.BindAddress,
		DNS: ClashDNSOptions{Enabled: doc.DNS.Enable, IPv6: doc.DNS.IPv6, EnhancedMode: doc.DNS.EnhancedMode,
			Nameservers: doc.DNS.Nameservers, FallbackNameservers: doc.DNS.Fallback, DefaultNameservers: doc.DNS.DefaultNameservers,
			ProxyNameservers: doc.DNS.ProxyNameservers, FakeIPRange: doc.DNS.FakeIPRange, FakeIPFilter: doc.DNS.FakeIPFilter, RespectRules: doc.DNS.RespectRules}}
	next.DefaultPolicy = doc.FinalPolicy
	next.Groups = groupsFromEditable(current.Groups, doc.ProxyGroups)
	next.Rules = rulesFromEditable(current.Rules, doc.Rules)
	resolveGroupReferences(current.Groups, &next)
	if !sameRules(current.Rules, next.Rules) {
		return current, []SourceError{{Line: clashProblemLine(source, "rules"), Path: "rules", Code: "shared_rules", Message: "routing rules are managed in the shared Rules editor"}}
	}
	return validateEditableResult(current, next, func(path string) int { return clashProblemLine(source, path) })
}

func sameRules(left, right []RoutingRule) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].Enabled != right[index].Enabled || left[index].Type != right[index].Type ||
			left[index].Value != right[index].Value || left[index].Policy != right[index].Policy ||
			left[index].NoResolve != right[index].NoResolve {
			return false
		}
	}
	return true
}

func groupsFromEditable(current []PolicyGroup, source []editableGroup) []PolicyGroup {
	out := make([]PolicyGroup, 0, len(source))
	for index, item := range source {
		group := PolicyGroup{ID: strings.TrimSpace(item.ID), Name: item.Name, Type: item.Type, Position: index, TestURL: item.TestURL, IntervalSeconds: item.IntervalSeconds,
			Clash: ClashGroupOptions{Lazy: item.Lazy, TimeoutMs: item.Timeout, MaxFailedTimes: item.MaxFailedTimes,
				DefaultSelected: item.DefaultSelected, IncludeAllProxies: item.IncludeAllProxies, Filter: item.Filter,
				ExcludeFilter: item.ExcludeFilter, ExpectedStatus: item.ExpectedStatus, DisableUDP: item.DisableUDP,
				Hidden: item.Hidden, Strategy: item.Strategy}}
		for memberIndex, target := range item.Members {
			group.Members = append(group.Members, GroupMember{Target: strings.TrimSpace(target), Position: memberIndex})
		}
		out = append(out, group)
	}
	return reconcileGroupIDs(current, out)
}

func rulesFromEditable(current []RoutingRule, source []editableRule) []RoutingRule {
	out := make([]RoutingRule, 0, len(source))
	for index, item := range source {
		out = append(out, RoutingRule{ID: strings.TrimSpace(item.ID), Enabled: item.Enabled, Type: item.Type, Value: item.Value, Policy: item.Policy, NoResolve: item.NoResolve, Position: index})
	}
	return reconcileRuleIDs(current, out)
}

func reconcileGroupIDs(current, source []PolicyGroup) []PolicyGroup {
	out := append([]PolicyGroup(nil), source...)
	used := map[string]bool{}
	currentByName := make(map[string]string, len(current))
	for _, group := range current {
		currentByName[strings.TrimSpace(group.Name)] = group.ID
	}
	for index := range out {
		out[index].ID = strings.TrimSpace(out[index].ID)
		if out[index].ID != "" && !used[out[index].ID] {
			used[out[index].ID] = true
		} else {
			out[index].ID = ""
		}
	}
	for index := range out {
		if out[index].ID != "" {
			continue
		}
		if id := currentByName[strings.TrimSpace(out[index].Name)]; id != "" && !used[id] {
			out[index].ID = id
			used[id] = true
		}
	}
	for index := range out {
		if out[index].ID != "" {
			continue
		}
		if index < len(current) && !used[current[index].ID] {
			out[index].ID = current[index].ID
			used[out[index].ID] = true
		}
	}
	reserved := currentGroupIDs(current)
	for id := range used {
		reserved[id] = true
	}
	for index := range out {
		if out[index].ID == "" {
			out[index].ID = nextSourceID("source-group", index+1, reserved)
			reserved[out[index].ID] = true
		}
	}
	return out
}

func reconcileRuleIDs(current, source []RoutingRule) []RoutingRule {
	out := append([]RoutingRule(nil), source...)
	used := map[string]bool{}
	reserved := currentRuleIDs(current)
	for index := range out {
		id := ""
		if index < len(current) {
			id = current[index].ID
		} else {
			id = strings.TrimSpace(out[index].ID)
		}
		if id == "" || used[id] {
			id = nextSourceID("source-rule", index+1, reserved)
		}
		out[index].ID = id
		used[id] = true
		reserved[id] = true
	}
	return out
}

func displayGroupReference(value string, groups []PolicyGroup) string {
	for _, group := range groups {
		if value == group.ID {
			return group.Name
		}
	}
	return value
}

func resolveGroupReferences(current []PolicyGroup, next *Config) {
	references := map[string]string{"DIRECT": "DIRECT", "REJECT": "REJECT", "ALL_PROXIES": "ALL_PROXIES"}
	for _, group := range current {
		references[group.ID] = group.ID
		references[group.Name] = group.ID
	}
	nextNameCounts := make(map[string]int, len(next.Groups))
	for _, group := range next.Groups {
		nextNameCounts[group.Name]++
	}
	for _, group := range next.Groups {
		references[group.ID] = group.ID
		if nextNameCounts[group.Name] == 1 {
			references[group.Name] = group.ID
		}
	}
	resolve := func(value string) string {
		if id := references[strings.TrimSpace(value)]; id != "" {
			return id
		}
		return value
	}
	next.DefaultPolicy = resolve(next.DefaultPolicy)
	for groupIndex := range next.Groups {
		for memberIndex := range next.Groups[groupIndex].Members {
			next.Groups[groupIndex].Members[memberIndex].Target = resolve(next.Groups[groupIndex].Members[memberIndex].Target)
		}
	}
	for ruleIndex := range next.Rules {
		next.Rules[ruleIndex].Policy = resolve(next.Rules[ruleIndex].Policy)
	}
}

func validateEditableResult(current, next Config, lineForPath func(string) int) (Config, []SourceError) {
	normalized, problems := NormalizeAndValidateConfig(next)
	if len(problems) == 0 {
		return normalized, nil
	}
	out := make([]SourceError, 0, len(problems))
	for _, problem := range problems {
		line := lineForPath(problem.Path)
		if line == 0 {
			line = 1
		}
		out = append(out, SourceError{Line: line, Path: problem.Path, Code: problem.Code, Message: problem.Message})
	}
	return current, out
}

var yamlLinePattern = regexp.MustCompile(`line ([0-9]+)`)

func yamlErrorLine(err error) int {
	if err == nil {
		return 0
	}
	match := yamlLinePattern.FindStringSubmatch(err.Error())
	if len(match) != 2 {
		return 0
	}
	line, _ := strconv.Atoi(match[1])
	return line
}

func yamlKeyLine(source []byte, key string) int {
	var node yaml.Node
	if err := yaml.Unmarshal(source, &node); err == nil && len(node.Content) > 0 {
		for i := 0; i+1 < len(node.Content[0].Content); i += 2 {
			if node.Content[0].Content[i].Value == key {
				return node.Content[0].Content[i].Line
			}
		}
	}
	return 0
}

func yamlHasRootKey(source []byte, key string) bool { return yamlKeyLine(source, key) > 0 }

var indexedSourcePath = regexp.MustCompile(`^(groups|rules)\[([0-9]+)\]`)

func clashProblemLine(source []byte, path string) int {
	rootKey := map[string]string{"clash_mixed_port": "mixed-port", "default_policy": "final-policy", "groups": "proxy-groups", "rules": "rules"}
	match := indexedSourcePath.FindStringSubmatch(path)
	if len(match) == 3 {
		index, _ := strconv.Atoi(match[2])
		section := rootKey[match[1]]
		var node yaml.Node
		if err := yaml.Unmarshal(source, &node); err == nil && len(node.Content) > 0 {
			mapping := node.Content[0]
			for i := 0; i+1 < len(mapping.Content); i += 2 {
				if mapping.Content[i].Value == section {
					sequence := mapping.Content[i+1]
					if sequence.Kind == yaml.SequenceNode && index < len(sequence.Content) {
						return sequence.Content[index].Line
					}
				}
			}
		}
	}
	for prefix, key := range rootKey {
		if strings.HasPrefix(path, prefix) {
			return yamlKeyLine(source, key)
		}
	}
	return 1
}

func currentGroupIDs(items []PolicyGroup) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item.ID] = true
	}
	return out
}
func currentRuleIDs(items []RoutingRule) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item.ID] = true
	}
	return out
}
func nextSourceID(prefix string, start int, used map[string]bool) string {
	for n := start; ; n++ {
		id := fmt.Sprintf("%s-%d", prefix, n)
		if !used[id] {
			return id
		}
	}
}

func renderEditableSurgeRule(rule RoutingRule, groups []PolicyGroup) string {
	types := map[RuleType]string{RuleDomain: "DOMAIN", RuleDomainSuffix: "DOMAIN-SUFFIX", RuleDomainKeyword: "DOMAIN-KEYWORD", RuleIPCIDR: "IP-CIDR", RuleIPCIDR6: "IP-CIDR6", RuleGeoIP: "GEOIP", RuleUserAgent: "USER-AGENT"}
	out := types[rule.Type] + "," + rule.Value + "," + displayGroupReference(rule.Policy, groups)
	if rule.NoResolve {
		out += ",no-resolve"
	}
	return out
}

func parseEditableSurge(current Config, source []byte) (Config, []SourceError) {
	next := current
	next.Groups, next.Rules = nil, nil
	section, pendingID := "", ""
	seenSections := map[string]bool{}
	managedMarker := false
	pathLines := map[string]int{}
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
			if section != "General" && section != "Proxy" && section != "Proxy Group" && section != "Rule" {
				return current, syntaxSourceError(lineNumber, "unsupported section")
			}
			if seenSections[section] {
				return current, syntaxSourceError(lineNumber, "duplicate section")
			}
			seenSections[section] = true
			pendingID = ""
			continue
		}
		if strings.HasPrefix(raw, "# netdock-id=") {
			pendingID = strings.TrimSpace(strings.TrimPrefix(raw, "# netdock-id="))
			continue
		}
		if section == "Proxy" {
			if raw == "# "+managedProxyMarker {
				managedMarker = true
				continue
			}
			if !strings.HasPrefix(raw, "#") {
				return current, []SourceError{{Line: lineNumber, Path: "proxy", Code: "managed", Message: "proxy nodes and credentials are managed by NetDock"}}
			}
			continue
		}
		if strings.HasPrefix(raw, "#") && !strings.HasPrefix(raw, "# disabled ") && !(section == "Proxy Group" && strings.Contains(raw, "=")) {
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
				next.Surge.LogLevel = value
				pathLines["surge_log_level"] = lineNumber
			case "final-policy":
				next.DefaultPolicy = value
				pathLines["default_policy"] = lineNumber
			case "dns-server":
				next.Surge.DNSServers = splitCSV(value)
			case "skip-proxy":
				next.Surge.SkipProxy = splitCSV(value)
			case "ipv6":
				next.Surge.IPv6 = value == "true"
			case "proxy-test-url":
				next.Surge.ProxyTestURL = value
			case "internet-test-url":
				next.Surge.InternetTestURL = value
			case "test-timeout":
				parsed, err := strconv.Atoi(value)
				if err != nil {
					return current, syntaxSourceError(lineNumber, "invalid test-timeout")
				}
				next.Surge.TestTimeoutSeconds = parsed
			default:
				return current, syntaxSourceError(lineNumber, "unsupported General setting")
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
			pathLines[fmt.Sprintf("groups[%d]", len(next.Groups))] = lineNumber
			group := PolicyGroup{ID: id, Name: name, Type: parseSurgeGroupType(parts[0]), Position: len(next.Groups)}
			for _, part := range parts[1:] {
				if strings.HasPrefix(part, "url=") {
					decoded, err := url.QueryUnescape(strings.TrimPrefix(part, "url="))
					if err != nil {
						return current, syntaxSourceError(lineNumber, "invalid encoded probe URL")
					}
					group.TestURL = decoded
				} else if strings.HasPrefix(part, "interval=") {
					var err error
					group.IntervalSeconds, err = strconv.Atoi(strings.TrimPrefix(part, "interval="))
					if err != nil {
						return current, syntaxSourceError(lineNumber, "invalid interval")
					}
				} else if strings.HasPrefix(part, "timeout=") {
					parsed, err := strconv.Atoi(strings.TrimPrefix(part, "timeout="))
					if err != nil {
						return current, syntaxSourceError(lineNumber, "invalid timeout")
					}
					group.Surge.TimeoutSeconds = parsed
				} else if part == "evaluate-before-use=true" {
					group.Surge.EvaluateBeforeUse = true
				} else if part == "no-alert=true" {
					group.Surge.NoAlert = true
				} else if part == "hidden=true" {
					group.Surge.Hidden = true
				} else if strings.HasPrefix(part, "category=") {
					group.Surge.Category = strings.TrimPrefix(part, "category=")
				} else if strings.HasPrefix(part, "underlying-proxy=") {
					group.Surge.UnderlyingProxy = strings.TrimPrefix(part, "underlying-proxy=")
				} else if part == "persistent=true" {
					group.Surge.Persistent = true
				} else if strings.Contains(part, "=") {
					return current, syntaxSourceError(lineNumber, "unsupported proxy group option")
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
			pathLines[fmt.Sprintf("rules[%d]", len(next.Rules))] = lineNumber
			ruleType, ok := parseSurgeRuleType(parts[0])
			if !ok {
				return current, []SourceError{{Line: lineNumber, Path: "rules", Code: "enum", Message: "unsupported rule type"}}
			}
			if len(parts) > 4 || (len(parts) == 4 && parts[3] != "no-resolve") {
				return current, syntaxSourceError(lineNumber, "unsupported rule option")
			}
			next.Rules = append(next.Rules, RoutingRule{ID: id, Enabled: enabled, Type: ruleType, Value: parts[1], Policy: parts[2], NoResolve: len(parts) == 4, Position: len(next.Rules)})
			pendingID = ""
		default:
			return current, syntaxSourceError(lineNumber, "setting appears outside a supported section")
		}
	}
	if err := scanner.Err(); err != nil {
		return current, []SourceError{{Line: 1, Path: "source", Code: "syntax", Message: "unable to read source"}}
	}
	for _, required := range []string{"General", "Proxy", "Proxy Group", "Rule"} {
		if !seenSections[required] {
			return current, syntaxSourceError(1, "missing required section: "+required)
		}
	}
	if !managedMarker {
		return current, []SourceError{{Line: 1, Path: "proxy", Code: "managed", Message: "managed proxy marker is required"}}
	}
	next.Groups = reconcileGroupIDs(current.Groups, next.Groups)
	next.Rules = reconcileRuleIDs(current.Rules, next.Rules)
	resolveGroupReferences(current.Groups, &next)
	if !sameRules(current.Rules, next.Rules) {
		return current, []SourceError{{Line: pathLines["rules[0]"], Path: "rules", Code: "shared_rules", Message: "routing rules are managed in the shared Rules editor"}}
	}
	return validateEditableResult(current, next, func(path string) int {
		if line := pathLines[path]; line != 0 {
			return line
		}
		for prefix, line := range pathLines {
			if strings.HasPrefix(path, prefix+".") {
				return line
			}
		}
		return 1
	})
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
	if value == "load-balance" {
		return GroupLoadBalance
	}
	return GroupType(value)
}
func parseSurgeRuleType(value string) (RuleType, bool) {
	types := map[string]RuleType{"DOMAIN": RuleDomain, "DOMAIN-SUFFIX": RuleDomainSuffix, "DOMAIN-KEYWORD": RuleDomainKeyword, "IP-CIDR": RuleIPCIDR, "IP-CIDR6": RuleIPCIDR6, "GEOIP": RuleGeoIP, "USER-AGENT": RuleUserAgent}
	result, ok := types[value]
	return result, ok
}
func syntaxSourceError(line int, message string) []SourceError {
	return []SourceError{{Line: line, Path: "source", Code: "syntax", Message: message}}
}
