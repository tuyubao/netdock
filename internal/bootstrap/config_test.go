package bootstrap_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"netdock/internal/bootstrap"
)

// testSecret is exactly 32 bytes: the minimum accepted session secret length.
const testSecret = "0123456789abcdef0123456789abcdef"

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	return path
}

func TestLoadConfig_MissingFileReturnsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for missing config file, got nil")
	}
}

func TestLoadConfig_InvalidJSONReturnsError(t *testing.T) {
	path := writeConfigFile(t, `{not json`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for invalid JSON, got nil")
	}
}

func TestLoadConfig_UnknownFieldRejected(t *testing.T) {
	content := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret + `","unknown_field":1}`
	path := writeConfigFile(t, content)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for unknown config field, got nil")
	}
}

func TestLoadConfig_MissingDataDirRejected(t *testing.T) {
	path := writeConfigFile(t, `{"session_secret":"`+testSecret+`"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for missing data_dir, got nil")
	}
}

func TestLoadConfig_RelativeDataDirRejected(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"relative/dir","session_secret":"`+testSecret+`"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for relative data_dir, got nil")
	}
}

func TestLoadConfig_MissingSessionSecretRejected(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for missing session_secret, got nil")
	}
}

func TestLoadConfig_ShortSessionSecretRejected(t *testing.T) {
	short := strings.Repeat("a", 31)
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+short+`"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for 31-byte session_secret, got nil")
	}
}

func TestLoadConfig_NonLoopbackAPIEndpointRejected(t *testing.T) {
	for _, endpoint := range []string{"0.0.0.0:10085", "10.0.0.5:10085", "localhost:10085"} {
		content := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret +
			`","xray_api_endpoint":"` + endpoint + `"}`
		path := writeConfigFile(t, content)
		if _, err := bootstrap.LoadConfigFrom(path); err == nil {
			t.Fatalf("expected error for non-loopback endpoint %q, got nil", endpoint)
		}
	}
}

func TestLoadConfig_AlteredAPIEndpointRejected(t *testing.T) {
	content := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret +
		`","xray_api_endpoint":"127.0.0.1:10086"}`
	path := writeConfigFile(t, content)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for altered endpoint port (endpoint is immutable), got nil")
	}
}

func TestLoadConfig_ValidMinimalConfig(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+`"}`)
	cfg, err := bootstrap.LoadConfigFrom(path)
	if err != nil {
		t.Fatalf("unexpected error for valid config: %v", err)
	}
	if cfg.DataDir != "/var/lib/netdock" {
		t.Errorf("DataDir = %q, want /var/lib/netdock", cfg.DataDir)
	}
	if cfg.SessionSecret != testSecret {
		t.Error("SessionSecret not loaded correctly")
	}
	if got := cfg.XrayAPIEndpoint(); got != bootstrap.XrayAPIEndpoint {
		t.Errorf("XrayAPIEndpoint() = %q, want fixed %q when omitted in file", got, bootstrap.XrayAPIEndpoint)
	}
	if got, want := cfg.DBPath(), "/var/lib/netdock/netdock.db"; got != want {
		t.Errorf("DBPath() = %q, want %q", got, want)
	}
}

func TestLoadConfig_ExplicitFixedEndpointAccepted(t *testing.T) {
	content := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret +
		`","xray_api_endpoint":"` + bootstrap.XrayAPIEndpoint + `"}`
	path := writeConfigFile(t, content)
	if _, err := bootstrap.LoadConfigFrom(path); err != nil {
		t.Fatalf("explicitly configured fixed endpoint must be accepted: %v", err)
	}
}

func TestLoadConfig_RespectsNetdockConfigEnv(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+`"}`)
	t.Setenv("NETDOCK_CONFIG", path)
	cfg, err := bootstrap.LoadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DataDir != "/var/lib/netdock" {
		t.Errorf("DataDir = %q, want /var/lib/netdock", cfg.DataDir)
	}
}

func TestLoadConfig_Task12Defaults(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+`"}`)
	cfg, err := bootstrap.LoadConfigFrom(path)
	if err != nil {
		t.Fatalf("LoadConfigFrom: %v", err)
	}
	if cfg.HTTPListen != "127.0.0.1:8080" {
		t.Fatalf("HTTPListen = %q, want loopback default", cfg.HTTPListen)
	}
	if cfg.KeysDir != "/var/lib/netdock/keys" {
		t.Fatalf("KeysDir = %q, want the data dir key directory", cfg.KeysDir)
	}
	if cfg.XrayBinaryPath != "" {
		t.Fatalf("XrayBinaryPath = %q, want empty when unset", cfg.XrayBinaryPath)
	}
}

func TestLoadConfig_RejectsNonLoopbackHTTPListen(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8080", "10.0.0.5:8080", "netdock.example:8080", "bad"} {
		path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+
			`","http_listen":"`+listen+`"}`)
		if _, err := bootstrap.LoadConfigFrom(path); err == nil {
			t.Fatalf("expected error for HTTP listen %q", listen)
		}
	}
}

func TestLoadConfig_RejectsRelativeXrayBinaryOrKeysDir(t *testing.T) {
	path := writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+
		`","xray_binary_path":"bin/xray"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for a relative xray_binary_path")
	}
	path = writeConfigFile(t, `{"data_dir":"/var/lib/netdock","session_secret":"`+testSecret+
		`","keys_dir":"keys"}`)
	if _, err := bootstrap.LoadConfigFrom(path); err == nil {
		t.Fatal("expected error for a relative keys_dir")
	}
}

func TestLoadConfig_PublicBaseURLMustBeHTTPSOrigin(t *testing.T) {
	base := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret + `"`
	for _, value := range []string{
		`"public_base_url":"http://panel.example.com"`,
		`"public_base_url":"https://user:pass@panel.example.com"`,
		`"public_base_url":"https://panel.example.com/?next=evil"`,
		`"public_base_url":"https://panel.example.com/#fragment"`,
	} {
		path := writeConfigFile(t, base+","+value+"}")
		if _, err := bootstrap.LoadConfigFrom(path); err == nil {
			t.Fatalf("public base URL %s was accepted", value)
		}
	}
	path := writeConfigFile(t, base+`,"public_base_url":"https://panel.example.com"}`)
	cfg, err := bootstrap.LoadConfigFrom(path)
	if err != nil {
		t.Fatalf("valid public base URL rejected: %v", err)
	}
	if cfg.PublicBaseURL != "https://panel.example.com" {
		t.Fatalf("public base URL = %q", cfg.PublicBaseURL)
	}
}

func TestLoadConfig_ControlModeRequiresAgentListenerAndTLS(t *testing.T) {
	base := `{"data_dir":"/var/lib/netdock","session_secret":"` + testSecret + `"`
	if _, err := bootstrap.LoadConfigFrom(writeConfigFile(t, base+`,"mode":"control"}`)); err == nil {
		t.Fatal("control mode without an Agent listener was accepted")
	}
	certFile := filepath.Join(t.TempDir(), "agent-tls.crt")
	keyFile := filepath.Join(t.TempDir(), "agent-tls.key")
	if err := os.WriteFile(certFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := base + `,"mode":"control","agent_listen":"127.0.0.1:9443","agent_tls_cert_file":"` +
		certFile + `","agent_tls_key_file":"` + keyFile + `"}`
	cfg, err := bootstrap.LoadConfigFrom(writeConfigFile(t, content))
	if err != nil {
		t.Fatalf("valid control config rejected: %v", err)
	}
	if cfg.Mode != bootstrap.ModeControl || cfg.AgentListen != "127.0.0.1:9443" {
		t.Fatalf("config = %+v", cfg)
	}
	bad := base + `,"mode":"other"}`
	if _, err := bootstrap.LoadConfigFrom(writeConfigFile(t, bad)); err == nil {
		t.Fatal("unknown mode was accepted")
	}
}
