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
	"syscall"

	"netdock/internal/bootstrap"
	"netdock/tests/e2e/supervisor"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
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
