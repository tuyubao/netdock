package process

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"netdock/internal/core"
)

// FileReader reads a file. Tests inject a fake /proc; production reads the
// real filesystem.
type FileReader interface {
	ReadFile(name string) ([]byte, error)
}

type osFileReader struct{}

func (osFileReader) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

// userHZ is the number of clock ticks per second of the values in
// /proc/<pid>/stat.
//
// Platform constraint: the starttime field is expressed in USER_HZ, the
// kernel's userspace clock-tick constant. Linux fixes USER_HZ at 100 for
// every architecture it supports (it is the ABI value exposed to
// userspace, not CONFIG_HZ), so this constant is valid for the NetDock
// target (Ubuntu 24.04, x86_64/arm64). A different kernel ABI would need a
// sysconf(_SC_CLK_TCK) probe instead.
const userHZ = 100

// bootIDPath is the kernel boot identifier used together with the raw
// starttime ticks to form a wall-clock-independent process identity.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// DefaultIdentityTimeout bounds one identity observation.
const DefaultIdentityTimeout = 2 * time.Second

// IdentityReaderConfig configures a SystemdIdentityReader.
type IdentityReaderConfig struct {
	// Runner runs systemctl; tests inject a fake.
	Runner CommandRunner
	// Files reads /proc; tests inject a fake.
	Files FileReader
	// Timeout bounds one observation.
	Timeout time.Duration
	// Now supplies the wall clock; tests pin it.
	Now func() time.Time
}

// SystemdIdentityReader observes the Xray process identity: the systemd
// main PID and the process start time read from /proc. It implements the
// traffic.ProcessIdentityProbe contract of Task 8.
type SystemdIdentityReader struct {
	runner  CommandRunner
	files   FileReader
	timeout time.Duration
	now     func() time.Time
}

// NewSystemdIdentityReader returns an identity reader.
func NewSystemdIdentityReader(cfg IdentityReaderConfig) (*SystemdIdentityReader, error) {
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	files := cfg.Files
	if files == nil {
		files = osFileReader{}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultIdentityTimeout
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &SystemdIdentityReader{runner: runner, files: files, timeout: timeout, now: now}, nil
}

// Probe returns the current Xray process identity.
//
// An inactive unit yields the zero identity (the core is simply not
// running). Anything else that cannot be observed unambiguously — a
// malformed PID, a missing or truncated /proc entry, an inconsistent
// uptime — is an error: a partial identity must never be mistaken for a
// trustworthy one, because the traffic epoch logic keys continuity on it.
func (r *SystemdIdentityReader) Probe(ctx context.Context) (core.CoreProcessIdentity, error) {
	const op = "process.SystemdIdentityReader.Probe"
	callCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	output, err := r.runner.Run(callCtx, "systemctl", "show", XrayUnit,
		"--property=MainPID", "--value", "--no-pager")
	if callCtx.Err() != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrDeadlineExceeded, op,
			"reading the main PID did not finish within %s", r.timeout)
	}
	if err != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op, "systemctl show failed: %v", err)
	}

	text := strings.TrimSpace(string(output))
	if text == "" || text == "0" {
		return core.CoreProcessIdentity{}, nil
	}
	pid, err := strconv.Atoi(text)
	if err != nil || pid <= 0 {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op,
			"the main PID %q is not a process id", text)
	}

	return r.probePID(pid)
}

func (r *SystemdIdentityReader) probePID(pid int) (core.CoreProcessIdentity, error) {
	const op = "process.probePID"
	stat, err := r.files.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op,
			"read the process stat: %v", err)
	}
	startTicks, err := parseStartTicks(stat)
	if err != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op, "%v", err)
	}
	bootID, err := r.readBootID()
	if err != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op, "%v", err)
	}
	uptime, err := r.readUptime()
	if err != nil {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op, "%v", err)
	}
	startSeconds := float64(startTicks) / userHZ
	age := uptime - startSeconds
	if age < 0 {
		return core.CoreProcessIdentity{}, core.NewErrorf(core.ErrUnavailable, op,
			"the process start time is newer than the system uptime")
	}
	return core.CoreProcessIdentity{
		PID:        pid,
		BootID:     bootID,
		StartTicks: startTicks,
		// Display value only: identity comparison uses BootID+StartTicks.
		StartedAt:     r.now().Add(-time.Duration(age * float64(time.Second))),
		UptimeSeconds: uint32(age),
	}, nil
}

// readBootID returns the kernel boot id.
func (r *SystemdIdentityReader) readBootID() (string, error) {
	content, err := r.files.ReadFile(bootIDPath)
	if err != nil {
		return "", fmt.Errorf("read the kernel boot id: %v", err)
	}
	bootID := strings.TrimSpace(string(content))
	if bootID == "" {
		return "", fmt.Errorf("the kernel boot id is empty")
	}
	return bootID, nil
}

// parseStartTicks extracts field 22 (starttime) of /proc/<pid>/stat. The
// comm field may contain spaces and parentheses, so parsing starts after
// the last ')'.
func parseStartTicks(stat []byte) (uint64, error) {
	closing := strings.LastIndex(string(stat), ")")
	if closing < 0 {
		return 0, fmt.Errorf("the process stat has no comm field")
	}
	fields := strings.Fields(string(stat[closing+1:]))
	// After the comm field the first token is field 3 (state); starttime is
	// field 22, so it is token 19.
	if len(fields) < 20 {
		return 0, fmt.Errorf("the process stat has %d fields after comm, want 22", len(fields)+2)
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the process start time is unparsable")
	}
	return ticks, nil
}

// readUptime returns the system uptime in seconds.
func (r *SystemdIdentityReader) readUptime() (float64, error) {
	content, err := r.files.ReadFile("/proc/uptime")
	if err != nil {
		return 0, fmt.Errorf("read the system uptime: %v", err)
	}
	fields := strings.Fields(string(content))
	if len(fields) == 0 {
		return 0, fmt.Errorf("the system uptime is empty")
	}
	uptime, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, fmt.Errorf("the system uptime is unparsable")
	}
	return uptime, nil
}
