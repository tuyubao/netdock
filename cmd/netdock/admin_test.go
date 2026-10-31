package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"netdock/internal/auth"
	"netdock/internal/database"
	"netdock/internal/secret"
)

const goodPassword = "correct horse battery staple"

func writeAdminConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	content, _ := json.Marshal(map[string]string{
		"data_dir":          dir,
		"session_secret":    strings.Repeat("s", 32),
		"xray_api_endpoint": "127.0.0.1:10085",
	})
	if err := os.WriteFile(configPath, content, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return configPath
}

func adminExists(t *testing.T, configPath, username, password string) bool {
	t.Helper()
	cfgContent, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var parsed struct {
		DataDir string `json:"data_dir"`
	}
	if err := json.Unmarshal(cfgContent, &parsed); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	db, err := database.Open(database.Config{
		Path: filepath.Join(parsed.DataDir, "netdock.db"), MaxOpenConns: 1, MaxIdleConns: 1, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		t.Fatalf("NewAdminRepository: %v", err)
	}
	_, err = repo.Authenticate(context.Background(), username, password)
	return err == nil
}

func TestRunAdminCreatesAnAdministratorWithoutLeakingThePassword(t *testing.T) {
	configPath := writeAdminConfig(t)
	var stdout, stderr bytes.Buffer
	code := runAdmin(
		[]string{"create", "--config", configPath, "--username", "admin"},
		strings.NewReader(goodPassword+"\n"), &stdout, &stderr, false, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), goodPassword) || strings.Contains(stderr.String(), goodPassword) {
		t.Fatal("the password was printed")
	}
	if !strings.Contains(stdout.String(), "administrator admin created") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if !adminExists(t, configPath, "admin", goodPassword) {
		t.Fatal("the administrator was not created with the stdin password")
	}
}

func TestRunAdminRejectsEmptyAndWeakPasswords(t *testing.T) {
	configPath := writeAdminConfig(t)
	for _, input := range []string{"\n", "short\n", "with\x00nul-and-long-enough\n"} {
		var stdout, stderr bytes.Buffer
		code := runAdmin([]string{"create", "--config", configPath, "--username", "admin"},
			strings.NewReader(input), &stdout, &stderr, false, nil)
		if code == 0 {
			t.Fatalf("input %q was accepted", input)
		}
		if strings.Contains(stderr.String(), "short") || strings.Contains(stderr.String(), "nul") {
			// The error must describe the rule, not echo the submitted value.
			if strings.Contains(stderr.String(), "short\n") {
				t.Fatalf("stderr echoes the submitted password: %q", stderr.String())
			}
		}
	}
}

func TestRunAdminRejectsAPasswordFlag(t *testing.T) {
	configPath := writeAdminConfig(t)
	var stdout, stderr bytes.Buffer
	code := runAdmin([]string{"create", "--config", configPath, "--username", "admin", "--password", "flag-secret-value"},
		strings.NewReader(goodPassword+"\n"), &stdout, &stderr, false, nil)
	if code == 0 {
		t.Fatal("a --password flag was accepted")
	}
	if strings.Contains(stderr.String(), "flag-secret-value") {
		t.Fatalf("stderr leaks the flag value: %q", stderr.String())
	}
}

func TestRunAdminIgnoresAnEnvironmentPassword(t *testing.T) {
	configPath := writeAdminConfig(t)
	t.Setenv("NETDOCK_ADMIN_PASSWORD", "environment-secret-value")
	var stdout, stderr bytes.Buffer
	code := runAdmin([]string{"create", "--config", configPath, "--username", "admin"},
		strings.NewReader(goodPassword+"\n"), &stdout, &stderr, false, nil)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}
	if !adminExists(t, configPath, "admin", goodPassword) {
		t.Fatal("the stdin password was not used")
	}
	if adminExists(t, configPath, "admin", "environment-secret-value") {
		t.Fatal("an environment variable password was accepted")
	}
}

func TestRunAdminUsesHiddenInputForATerminal(t *testing.T) {
	configPath := writeAdminConfig(t)
	called := false
	hidden := func() (string, error) {
		called = true
		return goodPassword, nil
	}
	var stdout, stderr bytes.Buffer
	code := runAdmin([]string{"create", "--config", configPath, "--username", "admin"},
		strings.NewReader("ignored-input\n"), &stdout, &stderr, true, hidden)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %s", code, stderr.String())
	}
	if !called {
		t.Fatal("the hidden reader was not used for a terminal")
	}
	if !adminExists(t, configPath, "admin", goodPassword) {
		t.Fatal("the hidden password was not used")
	}
	if strings.Contains(stdout.String(), goodPassword) || strings.Contains(stderr.String(), goodPassword) {
		t.Fatal("the password was printed")
	}
}
