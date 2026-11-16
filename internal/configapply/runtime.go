package configapply

import (
	"context"
	"fmt"
	"os"
	"strings"

	"netdock/internal/config"
	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/health"
)

type FileValidator struct {
	Validator config.Validator
	Dir       string
}

func (v FileValidator) Validate(ctx context.Context, _ string, content []byte, secrets []string) error {
	if v.Validator == nil {
		return core.NewError(core.ErrUnavailable, "configapply.FileValidator", "validator is unavailable")
	}
	if err := os.MkdirAll(v.Dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(v.Dir, "effective-*.json")
	if err != nil {
		return err
	}
	path := file.Name()
	defer os.Remove(path)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	report, err := v.Validator.Validate(ctx, path, secrets)
	if err != nil {
		return err
	}
	if !report.Valid {
		return fmt.Errorf("candidate rejected: %s", strings.Join(report.Errors, "; "))
	}
	return nil
}

type StoreWriter struct{ Store *config.Store }

func (w StoreWriter) Write(_ context.Context, nodeID string, content []byte) error {
	if w.Store == nil {
		return core.NewError(core.ErrUnavailable, "configapply.StoreWriter", "store is unavailable")
	}
	return w.Store.WriteRuntimeContent(nodeID, content)
}

type ProcessHealth struct{ Controller core.ProcessController }

func (h ProcessHealth) Check(ctx context.Context, _ string, _ []byte) error {
	if h.Controller == nil {
		return core.NewError(core.ErrUnavailable, "configapply.ProcessHealth", "controller is unavailable")
	}
	status, err := h.Controller.Status(ctx)
	if err != nil {
		return err
	}
	if !status.Running || status.PID <= 0 {
		return core.NewError(core.ErrUnavailable, "configapply.ProcessHealth", "Xray is not running")
	}
	return nil
}

type layeredChecker interface {
	Check(context.Context, health.DeploymentContext) health.HealthReport
}

// LayeredHealth verifies the exact bytes that were written using the same
// process, API, listener, canary, and runtime reconciliation checks as a
// regular deployment.
type LayeredHealth struct{ Checker layeredChecker }

func (h LayeredHealth) Check(ctx context.Context, _ string, content []byte) error {
	if h.Checker == nil {
		return core.NewError(core.ErrUnavailable, "configapply.LayeredHealth", "health checker is unavailable")
	}
	dc, err := deployment.ContextFromRendered(content)
	if err != nil {
		return fmt.Errorf("build health expectations: %w", err)
	}
	report := h.Checker.Check(ctx, dc)
	if !report.Healthy {
		return core.NewError(core.ErrUnavailable, "configapply.LayeredHealth", "health checks failed: "+strings.Join(report.FailedLayers(), ", "))
	}
	return nil
}
