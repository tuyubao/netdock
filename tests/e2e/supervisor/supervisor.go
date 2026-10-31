// Package e2esupervisor runs a real Xray child process for the isolated
// Task 14A end-to-end checks. It never uses systemd, pkill or killall and
// never touches host services.
//
// Every signal sent to the supervised child goes through the registered
// ProcessIdentity: the full identity (PID, executable, boot id, start ticks,
// work directory) is re-read and the configuration argument is re-proved
// before a pidfd is used. An unreadable, incomplete or changed identity fails
// closed and is never signalled.
package e2esupervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"netdock/internal/core"
)

// DefaultStopTimeout bounds the SIGTERM grace period before SIGKILL.
const DefaultStopTimeout = 5 * time.Second

// Xray supervises one real Xray process.
type Xray struct {
	BinaryPath string
	ConfigPath string
	LogPath    string
	PIDPath    string
	// Workdir is the isolated test directory the child must prove ownership
	// of through its argument vector.
	Workdir string

	// control serializes Start, Stop and Restart. mu guards the fields below.
	control sync.Mutex
	mu      sync.Mutex

	cmd      *exec.Cmd
	pid      int
	identity *ProcessIdentity
	exited   chan struct{}

	// Test seams. args defaults to the fixed `run -c <config>` argv.
	args        []string
	onSignal    func(syscall.Signal)
	stopTimeout time.Duration
}

// New returns a supervisor. The work directory is mandatory: no child is
// started, adopted or signalled without it.
func New(binaryPath, configPath, logPath, pidPath, workdir string) *Xray {
	return &Xray{
		BinaryPath: binaryPath, ConfigPath: configPath, LogPath: logPath,
		PIDPath: pidPath, Workdir: workdir, stopTimeout: DefaultStopTimeout,
	}
}

// Start launches Xray with the fixed argv `run -c <config>` (or the test
// argv), immediately registers the full process identity, and writes the PID
// file only after registration succeeded.
func (x *Xray) Start() error {
	x.control.Lock()
	defer x.control.Unlock()
	return x.startLocked()
}

func (x *Xray) startLocked() error {
	if err := x.validate(); err != nil {
		return err
	}
	x.mu.Lock()
	pid := x.pid
	identity := x.identity
	x.mu.Unlock()
	if pid != 0 {
		if identity == nil {
			return fmt.Errorf("refusing to start: pid %d has no verified identity", pid)
		}
		if identity.Alive() {
			return fmt.Errorf("xray is already running with pid %d", pid)
		}
	}

	logFile, err := os.OpenFile(x.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(x.BinaryPath, x.commandArgs()...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()

	pid = cmd.Process.Pid
	identity, err = x.registerProcess(pid)
	if err != nil {
		// A child we cannot prove is never signalled through the normal
		// path, but it is our own just-started child and must not leak.
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return fmt.Errorf("register xray identity: %w", err)
	}
	exited := make(chan struct{})
	x.mu.Lock()
	x.cmd = cmd
	x.pid = pid
	x.identity = identity
	x.exited = exited
	x.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	if x.PIDPath != "" {
		_ = os.WriteFile(x.PIDPath, []byte(strconv.Itoa(pid)+"\n"), 0o600)
	}
	return nil
}

// Adopt records an already-running Xray process. It proves the same full
// identity as Start and additionally requires the configured path to appear
// as an argument; an executable-only check is insufficient.
func (x *Xray) Adopt(pid int) error {
	x.control.Lock()
	defer x.control.Unlock()
	if err := x.validate(); err != nil {
		return err
	}
	identity, err := RegisterProcess(pid, x.Workdir)
	if err != nil {
		return fmt.Errorf("adopt pid %d: %w", pid, err)
	}
	if err := verifyConfigArg(pid, x.ConfigPath); err != nil {
		return fmt.Errorf("adopt pid %d: %w", pid, err)
	}
	if !sameExecutable(identity.Exe, x.BinaryPath) {
		return fmt.Errorf("adopt pid %d: exe %s does not match %s", pid, identity.Exe, x.BinaryPath)
	}
	x.mu.Lock()
	x.pid = pid
	x.identity = identity
	x.cmd = nil
	x.exited = nil
	x.mu.Unlock()
	return nil
}

// Stop terminates only the supervised process through its registered
// identity. SIGTERM is sent first through a pidfd; after the bounded grace
// period the same identity is re-verified and SIGKILL is sent through a
// pidfd. A missing or changed identity returns an error without signalling.
func (x *Xray) Stop() error {
	x.control.Lock()
	defer x.control.Unlock()
	_, err := x.stopLocked()
	return err
}

func (x *Xray) stopLocked() (*ProcessIdentity, error) {
	x.mu.Lock()
	pid := x.pid
	identity := x.identity
	exited := x.exited
	timeout := x.stopTimeout
	hook := x.onSignal
	x.mu.Unlock()
	if pid == 0 {
		return nil, nil
	}
	if identity == nil {
		return nil, fmt.Errorf("refusing to stop pid %d: no verified identity", pid)
	}
	if timeout <= 0 {
		timeout = DefaultStopTimeout
	}
	if !identity.Alive() {
		return identity, nil
	}
	if err := identity.Signal(syscall.SIGTERM); err != nil {
		return identity, fmt.Errorf("stop xray pid %d: %w", pid, err)
	}
	if hook != nil {
		hook(syscall.SIGTERM)
	}
	if waitForExit(identity, exited, timeout) {
		// A direct child is reaped before exited closes. An adopted process
		// can make identity verification fail a moment before /proc reports
		// it dead; treating that as a completed stop would let the caller
		// restart while the old PID is still running. Wait out that tiny
		// window, bounded by the same stop timeout.
		if waitForPIDDeath(identity, timeout) {
			return identity, nil
		}
	}
	if err := identity.Signal(syscall.SIGKILL); err != nil {
		return identity, fmt.Errorf("kill xray pid %d: %w", pid, err)
	}
	if hook != nil {
		hook(syscall.SIGKILL)
	}
	if !waitForExit(identity, exited, DefaultStopTimeout) || !waitForPIDDeath(identity, DefaultStopTimeout) {
		return identity, fmt.Errorf("xray pid %d survived SIGKILL", pid)
	}
	return identity, nil
}

// waitForPIDDeath waits until the recorded PID is no longer alive (including
// as a zombie) or the bound expires. It never signals the process.
func waitForPIDDeath(identity *ProcessIdentity, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for identity.Alive() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// Restart stops and starts the real Xray process. Start is only reached after
// the previous identity is confirmed terminated, and the new process gets its
// own full identity.
func (x *Xray) Restart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	x.control.Lock()
	defer x.control.Unlock()
	old, err := x.stopLocked()
	if err != nil {
		return err
	}
	if old != nil && old.Alive() {
		return fmt.Errorf("refusing to start: previous xray pid %d is still running", old.PID)
	}
	return x.startLocked()
}

// Status reports whether the supervised process is alive. A reused PID with a
// different identity is not the supervised process and is reported not
// running.
func (x *Xray) Status(context.Context) (core.ProcessStatus, error) {
	x.mu.Lock()
	pid := x.pid
	identity := x.identity
	x.mu.Unlock()
	running := identity != nil && identity.MatchesCurrent()
	return core.ProcessStatus{Running: running, PID: pid}, nil
}

// PID returns the supervised PID.
func (x *Xray) PID() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.pid
}

// Probe reads the real process identity from /proc.
func (x *Xray) Probe(context.Context) (core.CoreProcessIdentity, error) {
	x.mu.Lock()
	pid := x.pid
	identity := x.identity
	x.mu.Unlock()
	if pid == 0 || identity == nil || !identity.MatchesCurrent() {
		return core.CoreProcessIdentity{}, nil
	}
	uptimeContent, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return core.CoreProcessIdentity{}, err
	}
	fields := strings.Fields(string(uptimeContent))
	if len(fields) == 0 {
		return core.CoreProcessIdentity{}, fmt.Errorf("empty uptime")
	}
	uptime, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return core.CoreProcessIdentity{}, err
	}
	age := uptime - float64(identity.StartTicks)/100.0
	if age < 0 {
		return core.CoreProcessIdentity{}, fmt.Errorf("inconsistent process start time")
	}
	return core.CoreProcessIdentity{
		PID: identity.PID, BootID: identity.BootID, StartTicks: identity.StartTicks,
		StartedAt:     time.Now().Add(-time.Duration(age * float64(time.Second))),
		UptimeSeconds: uint32(age),
	}, nil
}

// BinaryDigest returns the SHA-256 of the supervised binary.
func (x *Xray) BinaryDigest() (string, error) {
	content, err := os.ReadFile(x.BinaryPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}

// commandArgs returns the fixed production argv unless a test seam is set.
func (x *Xray) commandArgs() []string {
	if len(x.args) > 0 {
		return append([]string(nil), x.args...)
	}
	return []string{"run", "-c", x.ConfigPath}
}

func (x *Xray) validate() error {
	if strings.TrimSpace(x.BinaryPath) == "" || !filepath.IsAbs(x.BinaryPath) {
		return fmt.Errorf("xray binary path must be absolute")
	}
	if !filepath.IsAbs(x.ConfigPath) {
		return fmt.Errorf("xray config path must be absolute")
	}
	if !filepath.IsAbs(x.Workdir) || filepath.Clean(x.Workdir) == string(filepath.Separator) {
		return fmt.Errorf("test workdir must be an absolute non-root directory")
	}
	return nil
}

// registerProcess establishes the full identity and proves the config and
// workdir ownership. Startup can race exec briefly, so the registration is
// retried with a strict bound.
func (x *Xray) registerProcess(pid int) (*ProcessIdentity, error) {
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for {
		identity, err := RegisterProcess(pid, x.Workdir)
		if err == nil {
			if err = verifyConfigArg(pid, x.ConfigPath); err == nil {
				if sameExecutable(identity.Exe, x.BinaryPath) {
					return identity, nil
				}
				err = fmt.Errorf("pid %d exe %s does not match %s", pid, identity.Exe, x.BinaryPath)
			}
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sameExecutable compares the /proc executable with the pinned binary path.
func sameExecutable(got, binary string) bool {
	want, err := filepath.EvalSymlinks(binary)
	if err != nil {
		want = binary
	}
	return strings.TrimSuffix(got, " (deleted)") == want
}

// waitForExit waits for a direct child to be reaped (exited) or, for an
// adopted process, for its identity to stop being alive.
func waitForExit(identity *ProcessIdentity, exited <-chan struct{}, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if exited != nil {
			select {
			case <-exited:
				return true
			default:
			}
		}
		if !identity.MatchesCurrent() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
