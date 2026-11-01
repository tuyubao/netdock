package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config is the immutable Agent process configuration.
type Config struct {
	DataDir             string `json:"data_dir"`
	NodeID              string `json:"node_id"`
	ControlURL          string `json:"control_url"`
	ControlCAFile       string `json:"control_ca_file"`
	EnrollmentTokenFile string `json:"enrollment_token_file"`
	CertFile            string `json:"cert_file"`
	KeyFile             string `json:"key_file"`
	TLSDir              string `json:"tls_dir"`
	XrayBinaryPath      string `json:"xray_binary_path"`
	AgentVersion        string `json:"agent_version"`
	CacheMaxBatches     int    `json:"cache_max_batches"`
	PollWait            string `json:"poll_wait"`
	TrafficInterval     string `json:"traffic_interval"`
}

// LoadConfig reads, strictly decodes and validates the Agent configuration.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("agent: read config %s: %w", path, err)
	}
	var cfg Config
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("agent: parse config %s: %w", path, err)
	}
	if err := cfg.normalizeAndValidate(); err != nil {
		return Config{}, fmt.Errorf("agent: invalid config %s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) normalizeAndValidate() error {
	if c.DataDir == "" || !filepath.IsAbs(c.DataDir) {
		return fmt.Errorf("data_dir must be an absolute path")
	}
	if strings.TrimSpace(c.NodeID) == "" || strings.ContainsAny(c.NodeID, "/\x00\r\n") {
		return fmt.Errorf("node_id is required")
	}
	parsed, err := url.Parse(c.ControlURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("control_url must be an https URL without userinfo, query or fragment")
	}
	c.ControlURL = strings.TrimSuffix(c.ControlURL, "/")
	if c.CertFile == "" {
		c.CertFile = filepath.Join(c.DataDir, "identity", "agent.crt")
	}
	if c.KeyFile == "" {
		c.KeyFile = filepath.Join(c.DataDir, "identity", "agent.key")
	}
	if !filepath.IsAbs(c.CertFile) || !filepath.IsAbs(c.KeyFile) {
		return fmt.Errorf("cert_file and key_file must be absolute paths")
	}
	if c.TLSDir == "" {
		c.TLSDir = filepath.Join(c.DataDir, "tls")
	}
	if !filepath.IsAbs(c.TLSDir) {
		return fmt.Errorf("tls_dir must be an absolute path")
	}
	if c.ControlCAFile != "" && !filepath.IsAbs(c.ControlCAFile) {
		return fmt.Errorf("control_ca_file must be an absolute path")
	}
	if c.XrayBinaryPath != "" && !filepath.IsAbs(c.XrayBinaryPath) {
		return fmt.Errorf("xray_binary_path must be an absolute path")
	}
	if c.CacheMaxBatches == 0 {
		c.CacheMaxBatches = 10000
	}
	if c.CacheMaxBatches < 100 || c.CacheMaxBatches > 100000 {
		return fmt.Errorf("cache_max_batches must be between 100 and 100000")
	}
	if c.AgentVersion == "" {
		c.AgentVersion = "0.1.0"
	}
	if c.PollWait == "" {
		c.PollWait = "25s"
	}
	if _, err := time.ParseDuration(c.PollWait); err != nil {
		return fmt.Errorf("poll_wait is invalid")
	}
	if c.TrafficInterval == "" {
		c.TrafficInterval = "5s"
	}
	if _, err := time.ParseDuration(c.TrafficInterval); err != nil {
		return fmt.Errorf("traffic_interval is invalid")
	}
	return nil
}

// StatePath returns the Agent-local SQLite path.
func (c Config) StatePath() string { return filepath.Join(c.DataDir, "agent.db") }

// KeyPath returns the Agent-local encryption key path.
func (c Config) KeyPath() string { return filepath.Join(c.DataDir, "agent.key") }

// PollWaitDuration returns the configured long-poll wait.
func (c Config) PollWaitDuration() time.Duration {
	value, _ := time.ParseDuration(c.PollWait)
	return value
}

// TrafficIntervalDuration returns the configured sampling interval.
func (c Config) TrafficIntervalDuration() time.Duration {
	value, _ := time.ParseDuration(c.TrafficInterval)
	return value
}
