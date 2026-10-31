// Package process implements the controlled systemd operations and the
// process identity observation of the Xray core.
//
// The package is deliberately narrow: the unit is fixed to xray.service, every
// external command runs with a fixed argv and an explicit timeout, and no
// shell is ever involved. Nothing here accepts a unit, command, address or
// file path from an HTTP request.
package process

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"netdock/internal/core"
)

// XrayUnit is the only systemd unit NetDock may control.
const XrayUnit = "xray.service"

// DefaultCommandTimeout bounds one systemctl invocation.
const DefaultCommandTimeout = 15 * time.Second

// CommandRunner runs an external command. Tests inject a fake; the
// production implementation is execRunner.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// execRunner runs a binary directly, without a shell.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

// ControllerConfig configures a SystemdController.
type ControllerConfig struct {
	// Unit must be empty (defaults to xray.service) or xray.service.
	Unit string
	// Runner overrides the command runner; tests inject a fake.
	Runner CommandRunner
	// Timeout bounds one systemctl invocation.
	Timeout time.Duration
}

// SystemdController implements core.ProcessController for xray.service.
type SystemdController struct {
	unit    string
	runner  CommandRunner
	timeout time.Duration
}

// NewSystemdController returns a controller. Any unit other than the fixed
// xray.service is rejected.
func NewSystemdController(cfg ControllerConfig) (*SystemdController, error) {
	unit := cfg.Unit
	if unit == "" {
		unit = XrayUnit
	}
	if unit != XrayUnit {
		return nil, core.NewErrorf(core.ErrInvalidArgument, "process.NewSystemdController",
			"unit %q is not allowed; only %q is controllable", unit, XrayUnit)
	}
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	return &SystemdController{unit: unit, runner: runner, timeout: timeout}, nil
}

// Status reports whether xray.service is active and its main PID.
func (c *SystemdController) Status(ctx context.Context) (core.ProcessStatus, error) {
	const op = "process.SystemdController.Status"
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	output, err := c.runner.Run(callCtx, "systemctl", "show", c.unit,
		"--property=ActiveState,MainPID", "--no-pager")
	if callCtx.Err() != nil {
		return core.ProcessStatus{}, core.NewErrorf(core.ErrDeadlineExceeded, op,
			"systemctl show did not finish within %s", c.timeout)
	}
	if err != nil {
		return core.ProcessStatus{}, core.NewErrorf(core.ErrUnavailable, op, "systemctl show failed: %v", err)
	}

	activeState, mainPID, err := parseUnitProperties(output)
	if err != nil {
		return core.ProcessStatus{}, core.NewErrorf(core.ErrUnavailable, op, "%v", err)
	}
	status := core.ProcessStatus{Running: activeState == "active" && mainPID > 0, PID: mainPID}
	return status, nil
}

// Restart restarts xray.service. A timeout means the job result was never
// observed: the caller must treat it as an unknown, retryable outcome rather
// than a definitive failure.
//
// The controller is a controlled capability, not a free-standing operation:
// the deployment service is its only caller and must hold the node mutation
// lease and the matching desired generation while restarting, so a process
// restart can never bypass the lease/fencing and recovery checkpoint
// constraints. No HTTP route may reach this method directly.
func (c *SystemdController) Restart(ctx context.Context) error {
	const op = "process.SystemdController.Restart"
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	output, err := c.runner.Run(callCtx, "systemctl", "restart", c.unit)
	if callCtx.Err() != nil {
		return core.NewErrorf(core.ErrDeadlineExceeded, op,
			"the restart job result was not observed within %s", c.timeout)
	}
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "systemctl restart failed: %s", redactCommandOutput(output, err))
	}
	return nil
}

// parseUnitProperties parses the Key=Value output of systemctl show.
func parseUnitProperties(output []byte) (activeState string, mainPID int, err error) {
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "ActiveState":
			activeState = value
		case "MainPID":
			pid, parseErr := strconv.Atoi(value)
			if parseErr != nil || pid < 0 {
				return "", 0, fmt.Errorf("unparsable MainPID %q", value)
			}
			mainPID = pid
		}
	}
	if activeState == "" {
		return "", 0, errors.New("the systemctl output carries no ActiveState")
	}
	return activeState, mainPID, nil
}

// redactCommandOutput renders a command failure without dumping an
// unbounded output. The output contains no credential, but it is bounded
// anyway.
func redactCommandOutput(output []byte, runErr error) string {
	message := strings.TrimSpace(string(output))
	if message == "" {
		message = runErr.Error()
	}
	const maxLength = 512
	if len(message) > maxLength {
		message = message[:maxLength] + "...[truncated]"
	}
	return message
}

// The controller is the core.ProcessController implementation.
var _ core.ProcessController = (*SystemdController)(nil)
