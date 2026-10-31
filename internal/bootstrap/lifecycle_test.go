package bootstrap_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"netdock/internal/bootstrap"
	"netdock/internal/secret"
)

func validTestConfig(t *testing.T) bootstrap.Config {
	t.Helper()
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatalf("create key directory: %v", err)
	}
	if err := secret.GenerateMasterKey(filepath.Join(keys, secret.KeyFileName(0))); err != nil {
		t.Fatalf("generate master key: %v", err)
	}
	return bootstrap.Config{
		DataDir:       dir,
		SessionSecret: testSecret,
		HTTPListen:    "127.0.0.1:0",
		KeysDir:       keys,
	}
}

func TestLifecycle_NewAppRejectsInvalidConfig(t *testing.T) {
	if _, err := bootstrap.NewApp(bootstrap.Config{}); err == nil {
		t.Fatal("expected error for invalid config, got nil")
	}
}

func TestLifecycle_NewAppAcceptsValidConfig(t *testing.T) {
	app, err := bootstrap.NewApp(validTestConfig(t))
	if err != nil {
		t.Fatalf("unexpected error for valid config: %v", err)
	}
	if app == nil {
		t.Fatal("app must not be nil")
	}
}

func TestLifecycle_RunReturnsWhenContextCancelled(t *testing.T) {
	app, err := bootstrap.NewApp(validTestConfig(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error on context cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

// TestLifecycle_RunSIGTERMShutsDownGracefully delivers a real SIGTERM to the
// test process and verifies that Run returns cleanly. Task 1 wires no external
// components, so a nil return also proves the exit path never invokes Xray or
// any other service.
func TestLifecycle_RunSIGTERMShutsDownGracefully(t *testing.T) {
	app, err := bootstrap.NewApp(validTestConfig(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Run(context.Background()) }()
	time.Sleep(200 * time.Millisecond) // allow signal.NotifyContext to install handlers
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error after SIGTERM: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after SIGTERM (graceful shutdown missing)")
	}
}
