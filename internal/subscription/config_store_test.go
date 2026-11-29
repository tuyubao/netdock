package subscription

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"netdock/internal/database"
)

func subscriptionConfigDB(t *testing.T) *ConfigStore {
	t.Helper()
	db, err := database.Open(database.DefaultConfig(filepath.Join(t.TempDir(), "netdock.db")))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate database: %v", err)
	}
	store, err := NewConfigStore(db)
	if err != nil {
		t.Fatalf("new config store: %v", err)
	}
	return store
}

func TestSubscriptionConfigDefaultAndOrderedRead(t *testing.T) {
	store := subscriptionConfigDB(t)
	cfg, err := store.Get(context.Background())
	if err != nil {
		t.Fatalf("get default config: %v", err)
	}
	if cfg.Revision != 1 || cfg.Title != "NetDock Subscription" || cfg.DefaultPolicy != "group-auto" || cfg.ClashMixedPort != 7890 {
		t.Fatalf("default config = %+v", cfg)
	}
	if cfg.Clash.Mode != "rule" || cfg.Clash.LogLevel != "info" || cfg.Clash.BindAddress != "*" || cfg.Clash.DNS.EnhancedMode != "fake-ip" {
		t.Fatalf("default Clash options = %+v", cfg.Clash)
	}
	if cfg.Surge.LogLevel != "info" || cfg.Surge.TestTimeoutSeconds != 5 {
		t.Fatalf("default Surge options = %+v", cfg.Surge)
	}
	if len(cfg.ClientCards) != 6 {
		t.Fatalf("client cards = %d, want 6", len(cfg.ClientCards))
	}
	wantClients := []string{"clash", "surge", "links", "singbox", "netdock", "v2ray"}
	for index, want := range wantClients {
		if cfg.ClientCards[index].Client != want || cfg.ClientCards[index].Position != index {
			t.Fatalf("client card %d = %+v, want %q at position %d", index, cfg.ClientCards[index], want, index)
		}
	}
	if !cfg.ClientCards[0].Enabled || !cfg.ClientCards[1].Enabled || !cfg.ClientCards[2].Enabled || cfg.ClientCards[3].Enabled || cfg.ClientCards[4].Enabled {
		t.Fatalf("default client enabled states = %+v", cfg.ClientCards)
	}
	if !cfg.ClientCards[5].Enabled {
		t.Fatalf("V2Ray client must be enabled by default: %+v", cfg.ClientCards[5])
	}
	if len(cfg.Groups) != 1 || cfg.Groups[0].ID != "group-auto" || cfg.Groups[0].Name != "AUTO" || cfg.Groups[0].Type != GroupSelect {
		t.Fatalf("default groups = %+v", cfg.Groups)
	}
	wantMembers := []string{"ALL_PROXIES", "DIRECT"}
	for index, want := range wantMembers {
		if cfg.Groups[0].Members[index].Target != want || cfg.Groups[0].Members[index].Position != index {
			t.Fatalf("default member %d = %+v", index, cfg.Groups[0].Members[index])
		}
	}
	if len(cfg.Rules) != 0 {
		t.Fatalf("default rules = %+v, want empty", cfg.Rules)
	}
	if cfg.Rules == nil {
		t.Fatal("default rules must be a non-nil empty slice so JSON clients receive []")
	}
}

func TestSubscriptionConfigReplaceIsAtomicAndRejectsStaleRevision(t *testing.T) {
	store := subscriptionConfigDB(t)
	if _, err := store.db.Exec(`INSERT INTO admins (id,username,password_hash,created_at_ms,updated_at_ms) VALUES ('admin-1','admin-1','x',1,1),('admin-2','admin-2','x',1,1)`); err != nil {
		t.Fatalf("insert admins: %v", err)
	}
	next := Config{
		Title: "Team subscription", Description: "Managed centrally", DefaultPolicy: "group-main",
		ClashMixedPort: 7891, SurgeLogLevel: "warning",
		Clash: ClashOptions{Mode: "global", LogLevel: "debug", IPv6: true, AllowLAN: true, BindAddress: "0.0.0.0", DNS: ClashDNSOptions{Enabled: true, IPv6: true, EnhancedMode: "redir-host", Nameservers: []string{"https://dns.example/dns-query"}}},
		Surge: SurgeOptions{LogLevel: "warning", DNSServers: []string{"system", "1.1.1.1"}, IPv6: true, ProxyTestURL: "https://proxy.example/", InternetTestURL: "https://internet.example/", TestTimeoutSeconds: 8},
		ClientCards: []ClientCard{
			{Client: "surge", Enabled: true, Position: 0},
			{Client: "clash", Enabled: true, Position: 1},
		},
		Groups: []PolicyGroup{
			{ID: "group-main", Name: "Main", Type: GroupSelect, Position: 0, Members: []GroupMember{{Target: "group-auto", Position: 0}, {Target: "DIRECT", Position: 1}}, Clash: ClashGroupOptions{DefaultSelected: "DIRECT", Hidden: true}, Surge: SurgeGroupOptions{Category: "Main", NoAlert: true}},
			{ID: "group-auto", Name: "Auto", Type: GroupURLTest, Position: 1, TestURL: "https://www.gstatic.com/generate_204", IntervalSeconds: 300, Members: []GroupMember{{Target: "ALL_PROXIES", Position: 0}}},
		},
		Rules: []RoutingRule{
			{ID: "rule-2", Enabled: true, Type: RuleIPCIDR, Value: "10.0.0.0/8", Policy: "DIRECT", NoResolve: true, Position: 0},
			{ID: "rule-1", Enabled: true, Type: RuleDomainSuffix, Value: "example.com", Policy: "group-main", Position: 1},
			{ID: "rule-agent", Enabled: true, Type: RuleUserAgent, Value: "*Telegram*", Policy: "group-main", Position: 2},
		},
	}

	saved, err := store.Replace(context.Background(), 1, next, "admin-1")
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if saved.Revision != 2 || saved.UpdatedByAdminID != "admin-1" || saved.Groups[0].ID != "group-main" || saved.Rules[0].ID != "rule-2" {
		t.Fatalf("saved config = %+v", saved)
	}
	if saved.Clash.Mode != "global" || saved.Clash.DNS.Nameservers[0] != "https://dns.example/dns-query" || saved.Surge.TestTimeoutSeconds != 8 {
		t.Fatalf("saved client options = clash:%+v surge:%+v", saved.Clash, saved.Surge)
	}
	if !saved.Groups[0].Clash.Hidden || saved.Groups[0].Surge.Category != "Main" {
		t.Fatalf("saved group options = %+v", saved.Groups[0])
	}
	if saved.Rules[2].Type != RuleUserAgent || saved.Rules[2].Value != "*Telegram*" {
		t.Fatalf("saved user-agent rule = %+v", saved.Rules[2])
	}

	stale := next
	stale.Title = "stale overwrite"
	if _, err := store.Replace(context.Background(), 1, stale, "admin-2"); !errors.Is(err, ErrConfigRevisionConflict) {
		t.Fatalf("stale replace error = %v, want ErrConfigRevisionConflict", err)
	}
	got, err := store.Get(context.Background())
	if err != nil {
		t.Fatalf("get after stale replace: %v", err)
	}
	if got.Title != "Team subscription" || got.Revision != 2 || len(got.Groups) != 2 || len(got.Rules) != 3 {
		t.Fatalf("config changed after stale replace: %+v", got)
	}
}
