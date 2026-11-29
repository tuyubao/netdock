package subscription

import (
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

const maxConfigProblems = 100
const maxRoutingRules = 10000

var (
	identifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	domainPattern     = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	geoIPPattern      = regexp.MustCompile(`^[A-Z]{2}$`)
)

type FieldError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// NormalizeAndValidateConfig copies, normalizes and validates a client config.
func NormalizeAndValidateConfig(input Config) (Config, []FieldError) {
	cfg := cloneConfig(input)
	normalizeClientOptions(&cfg)
	cfg.Title = strings.TrimSpace(cfg.Title)
	cfg.Description = strings.TrimSpace(cfg.Description)
	cfg.DefaultPolicy = strings.TrimSpace(cfg.DefaultPolicy)
	cfg.SurgeLogLevel = strings.ToLower(strings.TrimSpace(cfg.SurgeLogLevel))
	problems := make([]FieldError, 0)
	add := func(path, code, message string) {
		if len(problems) < maxConfigProblems {
			problems = append(problems, FieldError{Path: path, Code: code, Message: message})
		}
	}

	if cfg.Title == "" {
		add("title", "required", "title is required")
	} else if len(cfg.Title) > 120 {
		add("title", "length", "title is too long")
	} else if unsafeText(cfg.Title) {
		add("title", "characters", "title contains unsupported characters")
	}
	if len(cfg.Description) > 1000 {
		add("description", "length", "description is too long")
	} else if strings.ContainsAny(cfg.Description, "\x00") {
		add("description", "characters", "description contains unsupported characters")
	}
	if cfg.ClashMixedPort == 0 {
		add("clash_mixed_port", "range", "port must be between 1 and 65535")
	}
	if !containsString([]string{"notify", "info", "verbose", "warning"}, cfg.SurgeLogLevel) {
		add("surge_log_level", "enum", "unsupported Surge log level")
	}
	if !containsString([]string{"rule", "global", "direct"}, cfg.Clash.Mode) {
		add("clash.mode", "enum", "unsupported Clash mode")
	}
	if !containsString([]string{"silent", "error", "warning", "info", "debug"}, cfg.Clash.LogLevel) {
		add("clash.log_level", "enum", "unsupported Clash log level")
	}
	if cfg.Clash.BindAddress != "*" && net.ParseIP(cfg.Clash.BindAddress) == nil {
		add("clash.bind_address", "address", "bind address must be * or an IP address")
	}
	if !containsString([]string{"fake-ip", "redir-host"}, cfg.Clash.DNS.EnhancedMode) {
		add("clash.dns.enhanced_mode", "enum", "unsupported Clash DNS enhanced mode")
	}
	if !containsString([]string{"notify", "info", "verbose", "warning"}, cfg.Surge.LogLevel) {
		add("surge.log_level", "enum", "unsupported Surge log level")
	}
	if cfg.Surge.TestTimeoutSeconds < 1 || cfg.Surge.TestTimeoutSeconds > 60 {
		add("surge.test_timeout_seconds", "range", "Surge test timeout must be between 1 and 60 seconds")
	}
	for path, value := range map[string]string{"surge.proxy_test_url": cfg.Surge.ProxyTestURL, "surge.internet_test_url": cfg.Surge.InternetTestURL} {
		if value != "" {
			parsed, err := url.Parse(value)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
				add(path, "url", "test URL must be an HTTP or HTTPS URL")
			}
		}
	}

	supportedClients := map[string]bool{"clash": true, "surge": true, "v2ray": true, "links": true, "singbox": true, "netdock": true}
	clientIDs, clientPositions := map[string]bool{}, map[int]bool{}
	enabledClients := 0
	for index := range cfg.ClientCards {
		item := &cfg.ClientCards[index]
		item.Client = strings.ToLower(strings.TrimSpace(item.Client))
		path := indexed("client_cards", index)
		if !supportedClients[item.Client] {
			add(path+".client", "enum", "unsupported client")
		}
		if clientIDs[item.Client] {
			add(path+".client", "duplicate", "client appears more than once")
		}
		clientIDs[item.Client] = true
		if clientPositions[item.Position] {
			add(path+".position", "duplicate", "position appears more than once")
		}
		clientPositions[item.Position] = true
		if item.Enabled {
			enabledClients++
		}
		item.Position = index
	}
	if enabledClients == 0 {
		add("client_cards", "required", "at least one client must be enabled")
	}

	groupIDs, groupNames, groupPositions := map[string]bool{}, map[string]bool{}, map[int]bool{}
	for index := range cfg.Groups {
		group := &cfg.Groups[index]
		group.ID = strings.TrimSpace(group.ID)
		group.Name = strings.TrimSpace(group.Name)
		group.TestURL = strings.TrimSpace(group.TestURL)
		path := indexed("groups", index)
		if !identifierPattern.MatchString(group.ID) {
			add(path+".id", "characters", "group id is invalid")
		}
		if groupIDs[group.ID] {
			add(path+".id", "duplicate", "group id appears more than once")
		}
		groupIDs[group.ID] = true
		nameKey := strings.ToLower(group.Name)
		if group.Name == "" {
			add(path+".name", "required", "group name is required")
		} else if len(group.Name) > 80 {
			add(path+".name", "length", "group name is too long")
		} else if unsafeText(group.Name) {
			add(path+".name", "characters", "group name contains unsupported characters")
		}
		if nameKey == "direct" || nameKey == "reject" || nameKey == "all_proxies" {
			add(path+".name", "reserved", "group name is reserved by clients")
		}
		if groupNames[nameKey] {
			add(path+".name", "duplicate", "group name appears more than once")
		}
		groupNames[nameKey] = true
		if groupPositions[group.Position] {
			add(path+".position", "duplicate", "position appears more than once")
		}
		groupPositions[group.Position] = true
		group.Position = index
		if group.Type != GroupSelect && group.Type != GroupURLTest && group.Type != GroupFallback && group.Type != GroupLoadBalance {
			add(path+".type", "enum", "unsupported group type")
		}
		if group.Type == GroupSelect {
			if group.TestURL != "" {
				add(path+".test_url", "not_allowed", "select groups cannot probe")
			}
			if group.IntervalSeconds != 0 {
				add(path+".interval_seconds", "not_allowed", "select groups cannot probe")
			}
		} else if group.Type == GroupURLTest || group.Type == GroupFallback || group.Type == GroupLoadBalance {
			parsed, err := url.Parse(group.TestURL)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
				add(path+".test_url", "https", "probe URL must be an HTTPS URL")
			}
			if group.IntervalSeconds < 60 || group.IntervalSeconds > 86400 {
				add(path+".interval_seconds", "range", "probe interval must be between 60 and 86400 seconds")
			}
		}
		if len(group.Members) == 0 {
			add(path+".members", "required", "group needs at least one member")
		}
		if group.Clash.TimeoutMs < 0 || group.Clash.TimeoutMs > 120000 {
			add(path+".clash.timeout_ms", "range", "Clash timeout must be between 0 and 120000 milliseconds")
		}
		if group.Clash.MaxFailedTimes < 0 || group.Clash.MaxFailedTimes > 100 {
			add(path+".clash.max_failed_times", "range", "Clash max failed times must be between 0 and 100")
		}
		for optionPath, pattern := range map[string]string{path + ".clash.filter": group.Clash.Filter, path + ".clash.exclude_filter": group.Clash.ExcludeFilter} {
			if pattern != "" {
				if _, err := regexp.Compile(pattern); err != nil {
					add(optionPath, "regexp", "filter must be a valid regular expression")
				}
			}
		}
		if group.Surge.TimeoutSeconds < 0 || group.Surge.TimeoutSeconds > 300 {
			add(path+".surge.timeout_seconds", "range", "Surge timeout must be between 0 and 300 seconds")
		}
		if group.Surge.IconURL != "" {
			parsed, err := url.Parse(group.Surge.IconURL)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
				add(path+".surge.icon_url", "https", "Surge icon URL must be HTTPS")
			}
		}
		memberPositions := map[int]bool{}
		for memberIndex := range group.Members {
			member := &group.Members[memberIndex]
			member.Target = strings.TrimSpace(member.Target)
			memberPath := indexed(path+".members", memberIndex)
			if memberPositions[member.Position] {
				add(memberPath+".position", "duplicate", "position appears more than once")
			}
			memberPositions[member.Position] = true
			member.Position = memberIndex
		}
	}

	if cfg.DefaultPolicy != "DIRECT" && cfg.DefaultPolicy != "REJECT" && !groupIDs[cfg.DefaultPolicy] {
		add("default_policy", "reference", "default policy does not exist")
	}
	graph := make(map[string][]string, len(cfg.Groups))
	for groupIndex := range cfg.Groups {
		group := &cfg.Groups[groupIndex]
		for memberIndex, member := range group.Members {
			if member.Target != "DIRECT" && member.Target != "ALL_PROXIES" && !groupIDs[member.Target] {
				add(indexed(indexed("groups", groupIndex)+".members", memberIndex)+".target", "reference", "group member does not exist")
			}
			if groupIDs[member.Target] {
				graph[group.ID] = append(graph[group.ID], member.Target)
			}
		}
	}
	if graphHasCycle(graph, groupIDs) {
		add("groups", "cycle", "group references contain a cycle")
	}

	ruleIDs, rulePositions := map[string]bool{}, map[int]bool{}
	for index := range cfg.Rules {
		rule := &cfg.Rules[index]
		rule.ID = strings.TrimSpace(rule.ID)
		rule.Value = strings.TrimSpace(rule.Value)
		rule.Policy = strings.TrimSpace(rule.Policy)
		path := indexed("rules", index)
		if !identifierPattern.MatchString(rule.ID) {
			add(path+".id", "characters", "rule id is invalid")
		}
		if ruleIDs[rule.ID] {
			add(path+".id", "duplicate", "rule id appears more than once")
		}
		ruleIDs[rule.ID] = true
		if rulePositions[rule.Position] {
			add(path+".position", "duplicate", "position appears more than once")
		}
		rulePositions[rule.Position] = true
		rule.Position = index
		if rule.Policy != "DIRECT" && rule.Policy != "REJECT" && !groupIDs[rule.Policy] {
			add(path+".policy", "reference", "rule policy does not exist")
		}
		switch rule.Type {
		case RuleDomain, RuleDomainSuffix:
			rule.Value = strings.TrimSuffix(strings.ToLower(rule.Value), ".")
			if len(rule.Value) > 253 || !domainPattern.MatchString(rule.Value) {
				add(path+".value", "domain", "domain is invalid")
			}
		case RuleDomainKeyword:
			rule.Value = strings.ToLower(rule.Value)
			if rule.Value == "" || len(rule.Value) > 120 || unsafeRuleValue(rule.Value) {
				add(path+".value", "domain", "domain keyword is invalid")
			}
		case RuleIPCIDR, RuleIPCIDR6:
			ip, network, err := net.ParseCIDR(rule.Value)
			if err != nil || (rule.Type == RuleIPCIDR && ip.To4() == nil) || (rule.Type == RuleIPCIDR6 && (ip.To4() != nil || ip.To16() == nil)) {
				add(path+".value", "cidr", "CIDR is invalid for the selected rule type")
			} else {
				rule.Value = network.String()
			}
		case RuleGeoIP:
			rule.Value = strings.ToUpper(rule.Value)
			if !geoIPPattern.MatchString(rule.Value) {
				add(path+".value", "geoip", "GeoIP code must be a two-letter country code")
			}
		case RuleUserAgent:
			if rule.Value == "" || len(rule.Value) > 250 || unsafeRuleValue(rule.Value) {
				add(path+".value", "pattern", "user-agent pattern is invalid")
			}
		default:
			add(path+".type", "enum", "unsupported rule type")
		}
		if rule.NoResolve && rule.Type != RuleIPCIDR && rule.Type != RuleIPCIDR6 && rule.Type != RuleGeoIP {
			add(path+".no_resolve", "not_allowed", "no_resolve is only valid for IP rules")
		}
	}
	if len(cfg.Groups) > 100 {
		add("groups", "limit", "too many policy groups")
	}
	if len(cfg.Rules) > maxRoutingRules {
		add("rules", "limit", "too many routing rules")
	}
	sort.SliceStable(problems, func(i, j int) bool {
		if problems[i].Path == problems[j].Path {
			return problems[i].Code < problems[j].Code
		}
		return problems[i].Path < problems[j].Path
	})
	return cfg, problems
}

func normalizeClientOptions(cfg *Config) {
	if cfg.Clash.Mode == "" && cfg.Clash.LogLevel == "" && cfg.Clash.BindAddress == "" && cfg.Clash.DNS.EnhancedMode == "" {
		cfg.Clash = defaultClashOptions()
	} else {
		if cfg.Clash.Mode == "" {
			cfg.Clash.Mode = "rule"
		}
		if cfg.Clash.LogLevel == "" {
			cfg.Clash.LogLevel = clashLogLevel(cfg.SurgeLogLevel)
		}
		if cfg.Clash.BindAddress == "" {
			cfg.Clash.BindAddress = "*"
		}
		if cfg.Clash.DNS.EnhancedMode == "" {
			cfg.Clash.DNS.EnhancedMode = "fake-ip"
		}
	}
	if cfg.Surge.LogLevel == "" && cfg.Surge.TestTimeoutSeconds == 0 && cfg.Surge.DNSServers == nil {
		cfg.Surge = defaultSurgeOptions()
		if cfg.SurgeLogLevel != "" {
			cfg.Surge.LogLevel = cfg.SurgeLogLevel
		}
	} else {
		if cfg.Surge.LogLevel == "" {
			cfg.Surge.LogLevel = cfg.SurgeLogLevel
		}
		if cfg.Surge.TestTimeoutSeconds == 0 {
			cfg.Surge.TestTimeoutSeconds = 5
		}
	}
	if cfg.SurgeLogLevel == "" {
		cfg.SurgeLogLevel = cfg.Surge.LogLevel
	}
}

func cloneConfig(input Config) Config {
	out := input
	out.ClientCards = append([]ClientCard(nil), input.ClientCards...)
	out.Groups = make([]PolicyGroup, len(input.Groups))
	for index, group := range input.Groups {
		out.Groups[index] = group
		out.Groups[index].Members = append([]GroupMember(nil), group.Members...)
	}
	out.Rules = append([]RoutingRule(nil), input.Rules...)
	return out
}

func indexed(base string, index int) string {
	return base + "[" + strconvItoa(index) + "]"
}

func strconvItoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buffer [20]byte
	position := len(buffer)
	for value > 0 {
		position--
		buffer[position] = byte('0' + value%10)
		value /= 10
	}
	return string(buffer[position:])
}

func unsafeText(value string) bool {
	return strings.ContainsAny(value, "\r\n\x00,=[]")
}

func unsafeRuleValue(value string) bool {
	return strings.ContainsAny(value, "\r\n\x00,=[]")
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func graphHasCycle(graph map[string][]string, nodes map[string]bool) bool {
	state := make(map[string]uint8, len(nodes))
	var visit func(string) bool
	visit = func(node string) bool {
		if state[node] == 1 {
			return true
		}
		if state[node] == 2 {
			return false
		}
		state[node] = 1
		for _, next := range graph[node] {
			if visit(next) {
				return true
			}
		}
		state[node] = 2
		return false
	}
	for node := range nodes {
		if visit(node) {
			return true
		}
	}
	return false
}
