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
