// Package bootstrap loads immutable process configuration and owns the
// application lifecycle. Composition happens here; business rules do not.
package bootstrap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Process modes.
const (
	// ModeStandalone keeps the complete single-node write path.
	ModeStandalone = "standalone"
	// ModeControl runs the management API and Agent listener without a local
	// Xray write path.
	ModeControl = "control"
)

const (
	// XrayAPIEndpoint is the fixed Xray gRPC management endpoint required by
	// the approved architecture. It binds loopback only and is never
	// configurable through operator input; any other value is rejected.
	XrayAPIEndpoint = "127.0.0.1:10085"

	// ConfigEnvVar selects the configuration file path.
	ConfigEnvVar = "NETDOCK_CONFIG"

	// DefaultConfigPath is used when ConfigEnvVar is unset.
	DefaultConfigPath = "config.json"

	minSessionSecretLen = 32
)

// Config is the immutable process configuration. Construct it only via
// LoadConfig or LoadConfigFrom; both validate and normalize before returning.
type Config struct {
	ManagementNodeID string
	// DataDir is the explicit absolute directory holding NetDock state.
	DataDir string
	// SessionSecret protects administrator sessions; at least 32 bytes.
	SessionSecret string
	// HTTPListen is the management listener. It must bind loopback: the API
	// is reached through a local reverse proxy, never directly from the
	// network.
	HTTPListen string
	// XrayBinaryPath is the pinned Xray binary used for validation and the
	// version gate. It is optional; without it the core-dependent features
	// stay unavailable and readiness stays false.
	XrayBinaryPath string
	// KeysDir holds the versioned master key files.
	KeysDir string
	// TLSDir holds the certificate and private key files addressable by the
	// controlled TLS references of inbound management. Callers never supply
	// a path; only a file name inside this directory.
	TLSDir string
	// PublicBaseURL is the externally reachable HTTPS origin used to build
	// subscription URLs. It is optional; without it the API returns relative
	// URLs marked incomplete.
	PublicBaseURL string
	// Mode is standalone or control. The CLI selects it explicitly; the
	// config file may also declare it.
	Mode string
	// AgentListen is the dedicated Agent mTLS listener address used in
	// control mode.
	AgentListen string
	// AgentTLSCertFile and AgentTLSKeyFile are the Control server certificate
	// presented to Agents. They are separate from the Agent client CA and
	// from inbound TLS material.
	AgentTLSCertFile string
	AgentTLSKeyFile  string

	xrayAPIEndpoint string
}

// XrayAPIEndpoint returns the fixed Xray gRPC management endpoint.
func (c Config) XrayAPIEndpoint() string { return c.xrayAPIEndpoint }

// DBPath returns the SQLite database location derived from DataDir.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "netdock.db") }

// configFile is the on-disk representation of Config.
type configFile struct {
	ManagementNodeID string `json:"management_node_id"`
	DataDir          string `json:"data_dir"`
	SessionSecret    string `json:"session_secret"`
	XrayAPIEndpoint  string `json:"xray_api_endpoint"`
	HTTPListen       string `json:"http_listen"`
	XrayBinaryPath   string `json:"xray_binary_path"`
	KeysDir          string `json:"keys_dir"`
	TLSDir           string `json:"tls_dir"`
	PublicBaseURL    string `json:"public_base_url"`
	Mode             string `json:"mode"`
	AgentListen      string `json:"agent_listen"`
	AgentTLSCertFile string `json:"agent_tls_cert_file"`
	AgentTLSKeyFile  string `json:"agent_tls_key_file"`
}

// LoadConfig loads configuration from the path in ConfigEnvVar, or
// DefaultConfigPath when the variable is unset.
func LoadConfig() (Config, error) {
	path := os.Getenv(ConfigEnvVar)
	if path == "" {
		path = DefaultConfigPath
	}
	return LoadConfigFrom(path)
}

// LoadConfigFrom reads, decodes, validates, and normalizes the configuration
// file at path.
func LoadConfigFrom(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("bootstrap: read config %s: %w", path, err)
	}
	var cf configFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cf); err != nil {
		return Config{}, fmt.Errorf("bootstrap: parse config %s: %w", path, err)
	}
	cfg := Config{
		DataDir:          cf.DataDir,
		ManagementNodeID: strings.TrimSpace(cf.ManagementNodeID),
		SessionSecret:    cf.SessionSecret,
		HTTPListen:       cf.HTTPListen,
		XrayBinaryPath:   cf.XrayBinaryPath,
		KeysDir:          cf.KeysDir,
		TLSDir:           cf.TLSDir,
		PublicBaseURL:    cf.PublicBaseURL,
		Mode:             cf.Mode,
		AgentListen:      cf.AgentListen,
		AgentTLSCertFile: cf.AgentTLSCertFile,
		AgentTLSKeyFile:  cf.AgentTLSKeyFile,
		xrayAPIEndpoint:  cf.XrayAPIEndpoint,
	}
	if err := cfg.normalizeAndValidate(); err != nil {
		return Config{}, fmt.Errorf("bootstrap: invalid config %s: %w", path, err)
	}
	return cfg, nil
}

// normalizeAndValidate enforces the configuration invariants and fills the
// fixed Xray endpoint when the file omits it.
func (c *Config) normalizeAndValidate() error {
	if c.DataDir == "" {
		return fmt.Errorf("data_dir is required")
	}
	if !filepath.IsAbs(c.DataDir) {
		return fmt.Errorf("data_dir must be an absolute path, got %q", c.DataDir)
	}
	if len(strings.TrimSpace(c.SessionSecret)) < minSessionSecretLen {
		return fmt.Errorf("session_secret must be at least %d bytes", minSessionSecretLen)
	}
	if c.xrayAPIEndpoint == "" {
		c.xrayAPIEndpoint = XrayAPIEndpoint
	} else if c.xrayAPIEndpoint != XrayAPIEndpoint {
		return fmt.Errorf("xray_api_endpoint is fixed to %s, got %q", XrayAPIEndpoint, c.xrayAPIEndpoint)
	}
	if c.HTTPListen == "" {
		c.HTTPListen = "127.0.0.1:8080"
	}
	host, portText, err := net.SplitHostPort(c.HTTPListen)
	if err != nil {
		return fmt.Errorf("http_listen must be host:port: %w", err)
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return fmt.Errorf("http_listen must bind loopback, got %q", host)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("http_listen has an invalid port %q", portText)
	}
	if c.KeysDir == "" {
		c.KeysDir = filepath.Join(c.DataDir, "keys")
	}
	if !filepath.IsAbs(c.KeysDir) {
		return fmt.Errorf("keys_dir must be an absolute path, got %q", c.KeysDir)
	}
	if c.XrayBinaryPath != "" && !filepath.IsAbs(c.XrayBinaryPath) {
		return fmt.Errorf("xray_binary_path must be an absolute path, got %q", c.XrayBinaryPath)
	}
	if c.TLSDir == "" {
		c.TLSDir = filepath.Join(c.DataDir, "tls")
	}
	if !filepath.IsAbs(c.TLSDir) {
		return fmt.Errorf("tls_dir must be an absolute path, got %q", c.TLSDir)
	}
	if c.Mode == "" {
		c.Mode = ModeStandalone
	}
	if c.Mode != ModeStandalone && c.Mode != ModeControl {
		return fmt.Errorf("mode must be %s or %s", ModeStandalone, ModeControl)
	}
	if c.Mode == ModeControl {
		if strings.TrimSpace(c.AgentListen) == "" {
			return fmt.Errorf("agent_listen is required in control mode")
		}
		host, portText, err := net.SplitHostPort(c.AgentListen)
		if err != nil {
			return fmt.Errorf("agent_listen must be host:port: %w", err)
		}
		if _, err := strconv.Atoi(portText); err != nil {
			return fmt.Errorf("agent_listen has an invalid port")
		}
		_ = host
		if c.AgentTLSCertFile == "" || c.AgentTLSKeyFile == "" {
			return fmt.Errorf("agent_tls_cert_file and agent_tls_key_file are required in control mode")
		}
		if !filepath.IsAbs(c.AgentTLSCertFile) || !filepath.IsAbs(c.AgentTLSKeyFile) {
			return fmt.Errorf("Agent TLS certificate paths must be absolute")
		}
	}
	if strings.TrimSpace(c.PublicBaseURL) != "" {
		parsed, err := url.Parse(c.PublicBaseURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
			parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("public_base_url must be an https origin without userinfo, query or fragment")
		}
	}
	return nil
}
