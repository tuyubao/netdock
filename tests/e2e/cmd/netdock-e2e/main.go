// Command netdock-e2e composes the real NetDock application with a real-Xray
// child supervisor for the isolated Task 14A checks. It never uses systemd and
// never touches host state. Production builds use cmd/netdock.
package main

import (
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"

	"netdock/internal/bootstrap"
	"netdock/internal/core"
	"netdock/tests/e2e/supervisor"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// crashAfterRestartController is a test-only ProcessController decorator. It
// performs the real restart, writes a marker, and SIGKILLs this test process
// once. It never signals another process and is never used by cmd/netdock.
type crashAfterRestartController struct {
	core.ProcessController
	marker string
	armed  *atomic.Bool
}

func (c *crashAfterRestartController) Restart(ctx context.Context) error {
	err := c.ProcessController.Restart(ctx)
	if c.armed != nil && c.armed.CompareAndSwap(true, false) {
		if c.marker != "" {
			_ = os.WriteFile(c.marker, []byte("restart completed; crashing NetDock test process\n"), 0o600)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	return err
}

func run() error {
	cfgPath := os.Getenv("NETDOCK_CONFIG")
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	configPath := os.Getenv("NETDOCK_E2E_XRAY_CONFIG")
	logPath := os.Getenv("NETDOCK_E2E_XRAY_LOG")
	pidPath := os.Getenv("NETDOCK_E2E_XRAY_PID_FILE")
	netdockPIDPath := os.Getenv("NETDOCK_E2E_NETDOCK_PID_FILE")
	workdir := os.Getenv("NETDOCK_E2E_WORKDIR")
	if cfgPath == "" || binary == "" || configPath == "" || workdir == "" {
		return fmt.Errorf("NETDOCK_CONFIG, NETDOCK_XRAY_BINARY, NETDOCK_E2E_XRAY_CONFIG and NETDOCK_E2E_WORKDIR are required")
	}
	cfg, err := bootstrap.LoadConfigFrom(cfgPath)
	if err != nil {
		return err
	}
	supervisorProcess := e2esupervisor.New(binary, configPath, logPath, pidPath, workdir)
	adoptText := os.Getenv("NETDOCK_E2E_ADOPT_PID")
	keepAdoptedCore := os.Getenv("NETDOCK_E2E_KEEP_ADOPTED_CORE") == "1"
	if keepAdoptedCore && adoptText == "" {
		return fmt.Errorf("NETDOCK_E2E_KEEP_ADOPTED_CORE requires NETDOCK_E2E_ADOPT_PID")
	}
	stopSupervisedCore := true
	if adoptText != "" {
		pid, err := strconv.Atoi(adoptText)
		if err != nil {
			return fmt.Errorf("invalid adopt pid: %w", err)
		}
		if err := supervisorProcess.Adopt(pid); err != nil {
			return err
		}
		// E2E-3 keeps the test-owned core alive across a NetDock-only
		// restart. This opt-in is valid only with an adopted core and never
		// changes the default start/stop path.
		if keepAdoptedCore {
			stopSupervisedCore = false
		}
	} else if err := supervisorProcess.Start(); err != nil {
		return fmt.Errorf("start xray: %w", err)
	}
	if stopSupervisedCore {
		defer func() { _ = supervisorProcess.Stop() }()
	}
	if netdockPIDPath != "" {
		_ = os.WriteFile(netdockPIDPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}

	deps := bootstrap.RuntimeDeps{Controller: supervisorProcess, Identity: supervisorProcess}
	// Test-only crash boundary: after one real controlled restart, kill this
	// NetDock test process (not the core) so the real persisted APPLYING
	// state can be recovered. Production never sets this environment.
	if os.Getenv("NETDOCK_E2E_CRASH_AFTER_RESTART") == "1" {
		crash := &crashAfterRestartController{
			ProcessController: supervisorProcess,
			marker:            os.Getenv("NETDOCK_E2E_CRASH_MARKER"),
			armed:             new(atomic.Bool),
		}
		crash.armed.Store(true)
		deps.Controller = crash
	}
	if certPath := os.Getenv("NETDOCK_E2E_TLS_CERT"); certPath != "" {
		pem, err := os.ReadFile(certPath)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("invalid TLS certificate")
		}
		deps.HealthRootCAs = pool
		deps.HealthServerName = os.Getenv("NETDOCK_E2E_TLS_SERVER_NAME")
	}
	app, err := bootstrap.NewAppWithDeps(cfg, deps)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return app.Run(ctx)
}
