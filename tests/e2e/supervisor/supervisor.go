// Package e2esupervisor runs a real Xray child process for the isolated
// Task 14A end-to-end checks. It only ever signals the PID it started or
// adopted after verifying /proc/<pid>/exe matches the pinned binary. It never
// uses pkill/killall and never touches host services.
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

// Xray supervises one real Xray process.
type Xray struct {
	BinaryPath string
	ConfigPath string
	LogPath    string
	PIDPath    string

	mu     sync.Mutex
	cmd    *exec.Cmd
	pid    int
	exited chan struct{}
}

// New returns a supervisor.
func New(binaryPath, configPath, logPath, pidPath string) *Xray {
	return &Xray{BinaryPath: binaryPath, ConfigPath: configPath, LogPath: logPath, PIDPath: pidPath}
}

// Start launches Xray with the fixed argv `run -c <config>`.
func (x *Xray) Start() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.pid != 0 && processAlive(x.pid) {
		return fmt.Errorf("xray is already running with pid %d", x.pid)
	}
	logFile, err := os.OpenFile(x.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(x.BinaryPath, "run", "-c", x.ConfigPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()
	x.cmd = cmd
	x.pid = cmd.Process.Pid
	x.exited = make(chan struct{})
	pid := x.pid
	go func() {
		_ = cmd.Wait()
		close(x.exited)
	}()
	if x.PIDPath != "" {
		_ = os.WriteFile(x.PIDPath, []byte(strconv.Itoa(pid)+"\n"), 0o600)
	}
	return nil
}

// Adopt records an already-running Xray process after verifying its binary.
func (x *Xray) Adopt(pid int) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := verifyOwnership(pid, x.BinaryPath); err != nil {
		return err
	}
	x.pid = pid
	x.cmd = nil
	x.exited = nil
	return nil
}

// Stop terminates only the supervised PID after re-verifying its binary.
func (x *Xray) Stop() error {
	x.mu.Lock()
	pid := x.pid
	exited := x.exited
	x.mu.Unlock()
	if pid == 0 || !processAlive(pid) {
		return nil
	}
	if err := verifyOwnership(pid, x.BinaryPath); err != nil {
		return err
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	if exited != nil {
		select {
		case <-exited:
			return nil
		case <-time.After(5 * time.Second):
		}
	} else {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !processAlive(pid) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	return nil
}

// Status reports whether the supervised process is alive.
func (x *Xray) Status(context.Context) (core.ProcessStatus, error) {
	x.mu.Lock()
	pid := x.pid
	x.mu.Unlock()
	return core.ProcessStatus{Running: pid != 0 && processAlive(pid), PID: pid}, nil
}

// Restart stops and starts the real Xray process.
func (x *Xray) Restart(context.Context) error {
	if err := x.Stop(); err != nil {
		return err
	}
	return x.Start()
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
	x.mu.Unlock()
	if pid == 0 || !processAlive(pid) {
		return core.CoreProcessIdentity{}, nil
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return core.CoreProcessIdentity{}, err
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return core.CoreProcessIdentity{}, err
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
	ticks, err := startTicks(stat)
	if err != nil {
		return core.CoreProcessIdentity{}, err
	}
	age := uptime - float64(ticks)/100.0
	if age < 0 {
		return core.CoreProcessIdentity{}, fmt.Errorf("inconsistent process start time")
	}
	return core.CoreProcessIdentity{
		PID: pid, BootID: strings.TrimSpace(string(bootID)), StartTicks: ticks,
		StartedAt:     time.Now().Add(-time.Duration(age * float64(time.Second))),
		UptimeSeconds: uint32(age),
	}, nil
}

func startTicks(stat []byte) (uint64, error) {
	closing := strings.LastIndex(string(stat), ")")
	if closing < 0 {
		return 0, fmt.Errorf("malformed stat")
	}
	fields := strings.Fields(string(stat[closing+1:]))
	if len(fields) < 20 {
		return 0, fmt.Errorf("truncated stat")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// verifyOwnership compares /proc/<pid>/exe with the pinned binary.
func verifyOwnership(pid int, binary string) error {
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return fmt.Errorf("read process executable: %w", err)
	}
	want, err := filepath.EvalSymlinks(binary)
	if err != nil {
		want = binary
	}
	got := strings.TrimSuffix(exe, " (deleted)")
	if got != want {
		return fmt.Errorf("pid %d is not the test Xray (exe %s, want %s)", pid, got, want)
	}
	return nil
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
