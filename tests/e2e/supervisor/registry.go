package e2esupervisor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Termination outcomes reported by Registry.Terminate.
const (
	TerminationNone    = "none"
	TerminationSIGTERM = "SIGTERM"
	TerminationSIGKILL = "SIGKILL"
)

// ProcessIdentity is the verified identity of a test-created child process.
type ProcessIdentity struct {
	PID        int
	Exe        string
	BootID     string
	StartTicks uint64
	Workdir    string
}

// RegisterProcess records a child process identity. It fails closed when the
// process, its /proc identity, or its work-directory ownership cannot be
// proven. Ownership is proven by the absolute test work directory appearing
// in the process command line: NetDock runs from <workdir>/netdock-e2e and
// Xray loads <workdir>/data/config/runtime/current.json.
func RegisterProcess(pid int, workdir string) (*ProcessIdentity, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid %d", pid)
	}
	if !filepath.IsAbs(workdir) {
		return nil, fmt.Errorf("workdir %q is not absolute", workdir)
	}
	workdir = filepath.Clean(workdir)
	if workdir == string(filepath.Separator) {
		return nil, fmt.Errorf("workdir %q is not a test directory", workdir)
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return nil, fmt.Errorf("read pid %d executable: %w", pid, err)
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, fmt.Errorf("read boot id: %w", err)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, fmt.Errorf("read pid %d stat: %w", pid, err)
	}
	ticks, err := startTicks(stat)
	if err != nil {
		return nil, err
	}
	if err := verifyWorkdir(pid, workdir); err != nil {
		return nil, err
	}
	return &ProcessIdentity{
		PID: pid, Exe: strings.TrimSuffix(exe, " (deleted)"),
		BootID: strings.TrimSpace(string(bootID)), StartTicks: ticks, Workdir: workdir,
	}, nil
}

// readArgv returns the NUL-separated argument vector of a process. The empty
// terminator after the last argument is dropped.
func readArgv(pid int) ([]string, error) {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	fields := bytes.Split(cmdline, []byte{0})
	argv := make([]string, 0, len(fields))
	for _, field := range fields {
		if len(field) == 0 {
			continue
		}
		argv = append(argv, string(field))
	}
	return argv, nil
}

// verifyWorkdir proves that at least one argument is the test work directory
// itself or lies inside it. Matching is per NUL-separated argv element, not a
// substring of the whole command line, so "/tmp/test/work-sibling" cannot
// satisfy "/tmp/test/work".
func verifyWorkdir(pid int, workdir string) error {
	argv, err := readArgv(pid)
	if err != nil {
		return fmt.Errorf("read pid %d command line: %w", pid, err)
	}
	prefix := workdir + string(filepath.Separator)
	for _, arg := range argv {
		if arg == workdir || strings.HasPrefix(arg, prefix) {
			return nil
		}
	}
	return fmt.Errorf("pid %d has no argument equal to or inside test workdir %q", pid, workdir)
}

// verifyConfigArg proves that configPath appears as an exact argument. It
// complements the work-directory check for the supervised Xray process.
func verifyConfigArg(pid int, configPath string) error {
	if !filepath.IsAbs(configPath) {
		return fmt.Errorf("config path %q is not absolute", configPath)
	}
	argv, err := readArgv(pid)
	if err != nil {
		return fmt.Errorf("read pid %d command line: %w", pid, err)
	}
	for _, arg := range argv {
		if arg == filepath.Clean(configPath) {
			return nil
		}
	}
	return fmt.Errorf("pid %d does not reference config %q as an argument", pid, configPath)
}

// SameProcess reports whether both identities describe the same process
// incarnation. PID alone is insufficient: a reused PID has different start
// ticks and possibly a different executable.
func (p *ProcessIdentity) SameProcess(other *ProcessIdentity) bool {
	return p != nil && other != nil &&
		p.PID == other.PID && p.Exe == other.Exe && p.BootID == other.BootID &&
		p.StartTicks == other.StartTicks && p.Workdir == other.Workdir
}

// Alive reports whether the recorded process still exists and is neither a
// zombie nor dead. A zombie has already terminated; it must not be signalled
// and must be reaped by its parent.
func (p *ProcessIdentity) Alive() bool {
	if p == nil || p.PID <= 0 {
		return false
	}
	if syscall.Kill(p.PID, 0) != nil {
		return false
	}
	state, err := processState(p.PID)
	if err != nil {
		return false
	}
	return state != 'Z' && state != 'X'
}

// MatchesCurrent re-reads the process identity and reports whether the PID
// still names the same process incarnation. It returns false for an exited,
// zombie or reused PID, and whenever the identity or work-directory ownership
// cannot be proven.
func (p *ProcessIdentity) MatchesCurrent() bool {
	if p == nil || !p.Alive() {
		return false
	}
	current, err := RegisterProcess(p.PID, p.Workdir)
	if err != nil {
		return false
	}
	return p.SameProcess(current)
}

// Signal re-reads the process identity and sends SIGTERM or SIGKILL only when
// every recorded field still matches and the work-directory ownership is
// proven again. A pidfd pins the process instance before the re-check, so a
// PID reused after verification cannot receive the signal. Any unreadable or
// changed identity fails closed: the process is never signalled.
func (p *ProcessIdentity) Signal(sig syscall.Signal) error {
	if p == nil {
		return fmt.Errorf("nil process identity")
	}
	if sig != syscall.SIGTERM && sig != syscall.SIGKILL {
		return fmt.Errorf("refusing to send signal %v to pid %d: only SIGTERM and SIGKILL are allowed", sig, p.PID)
	}
	if !p.Alive() {
		return fmt.Errorf("pid %d is not running", p.PID)
	}
	fd, err := unix.PidfdOpen(p.PID, 0)
	if err != nil {
		return fmt.Errorf("refusing to signal pid %d: open pidfd: %w", p.PID, err)
	}
	defer unix.Close(fd)
	current, err := RegisterProcess(p.PID, p.Workdir)
	if err != nil {
		return fmt.Errorf("refusing to signal pid %d: %w", p.PID, err)
	}
	if !p.SameProcess(current) {
		return fmt.Errorf("refusing to signal pid %d: identity changed", p.PID)
	}
	if err := unix.PidfdSendSignal(fd, sig, nil, 0); err != nil {
		return fmt.Errorf("signal pid %d: %w", p.PID, err)
	}
	return nil
}

// Registry tracks test-created children for signalling and cleanup.
type Registry struct {
	mu    sync.Mutex
	items []*ProcessIdentity
}

// Register records a child after verifying its identity and returns a copy of
// the recorded identity. A failure is returned to the caller and nothing is
// recorded.
func (r *Registry) Register(pid int, workdir string) (*ProcessIdentity, error) {
	identity, err := RegisterProcess(pid, workdir)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.items = append(r.items, identity)
	r.mu.Unlock()
	copy := *identity
	return &copy, nil
}

// Identity returns a copy of the identity registered for pid.
func (r *Registry) Identity(pid int) (*ProcessIdentity, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range r.items {
		if item.PID == pid {
			copy := *item
			return &copy, true
		}
	}
	return nil, false
}

// Signal sends a signal through the registered identity. An unregistered PID
// is refused; the identity itself re-verifies before signalling.
func (r *Registry) Signal(pid int, sig syscall.Signal) error {
	identity, ok := r.Identity(pid)
	if !ok {
		return fmt.Errorf("pid %d is not registered", pid)
	}
	return identity.Signal(sig)
}

// Terminate sends SIGTERM through the registered identity, waits up to
// timeout for the process to end, and only then re-verifies the same identity
// and sends SIGKILL. It reports which signal ended the process. A process
// that is already gone returns TerminationNone without signalling.
func (r *Registry) Terminate(pid int, timeout time.Duration) (string, error) {
	identity, ok := r.Identity(pid)
	if !ok {
		return "", fmt.Errorf("pid %d is not registered", pid)
	}
	if !identity.Alive() {
		return TerminationNone, nil
	}
	if err := identity.Signal(syscall.SIGTERM); err != nil {
		return "", err
	}
	deadline := time.Now().Add(timeout)
	for identity.MatchesCurrent() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !identity.MatchesCurrent() {
		return TerminationSIGTERM, nil
	}
	if err := identity.Signal(syscall.SIGKILL); err != nil {
		return TerminationSIGTERM, err
	}
	deadline = time.Now().Add(5 * time.Second)
	for identity.MatchesCurrent() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if identity.MatchesCurrent() {
		return TerminationSIGKILL, fmt.Errorf("pid %d survived SIGKILL", pid)
	}
	return TerminationSIGKILL, nil
}

// Cleanup kills only registered children whose workdir matches and whose
// identity is re-verified by Signal. It returns a human-readable log.
func (r *Registry) Cleanup(workdir string) []string {
	workdir = filepath.Clean(workdir)
	r.mu.Lock()
	items := append([]*ProcessIdentity(nil), r.items...)
	r.mu.Unlock()
	var log []string
	for _, item := range items {
		if item.Workdir != workdir || !item.Alive() {
			continue
		}
		if err := item.Signal(syscall.SIGKILL); err != nil {
			log = append(log, fmt.Sprintf("pid %d not killed: %v", item.PID, err))
			continue
		}
		deadline := time.Now().Add(5 * time.Second)
		for item.Alive() && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if item.Alive() {
			log = append(log, fmt.Sprintf("pid %d survived SIGKILL", item.PID))
			continue
		}
		log = append(log, fmt.Sprintf("killed pid %d (%s)", item.PID, item.Exe))
	}
	return log
}

// startTicks reads the process start time in clock ticks since boot from
// /proc/<pid>/stat. The comm field is parenthesised and may contain spaces, so
// parsing starts after the last ')'.
func startTicks(stat []byte) (uint64, error) {
	closing := strings.LastIndex(string(stat), ")")
	if closing < 0 {
		return 0, fmt.Errorf("malformed stat")
	}
	fields := strings.Fields(string(stat)[closing+1:])
	if len(fields) < 20 {
		return 0, fmt.Errorf("truncated stat")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

// processState reads the single-letter process state from /proc/<pid>/stat.
// The comm field is parenthesised and may contain spaces, so parsing starts
// after the last ')'.
func processState(pid int) (byte, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	closing := strings.LastIndex(string(stat), ")")
	if closing < 0 {
		return 0, fmt.Errorf("malformed stat for pid %d", pid)
	}
	fields := strings.Fields(string(stat)[closing+1:])
	if len(fields) == 0 || len(fields[0]) == 0 {
		return 0, fmt.Errorf("truncated stat for pid %d", pid)
	}
	return fields[0][0], nil
}
