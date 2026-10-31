package e2esupervisor

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRegistryHelperProcess is the child used by the registry tests. It
// blocks until signalled; the parent controls whether SIGTERM is ignored.
func TestRegistryHelperProcess(t *testing.T) {
	if os.Getenv("NETDOCK_REGISTRY_HELPER") != "1" {
		return
	}
	if os.Getenv("NETDOCK_REGISTRY_IGNORE_TERM") == "1" {
		signal.Ignore(syscall.SIGTERM)
	}
	if path := os.Getenv("NETDOCK_REGISTRY_READY_FILE"); path != "" {
		_ = os.WriteFile(path, []byte("ready\n"), 0o600)
	}
	for {
		time.Sleep(time.Second)
	}
}

// startRegistryHelper starts the helper with the test work directory in its
// command line, which is the ownership proof RegisterProcess requires.
func startRegistryHelper(t *testing.T, workdir string, ignoreTerm bool) *exec.Cmd {
	t.Helper()
	ready := filepath.Join(workdir, "registry-helper-ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestRegistryHelperProcess$", "--", workdir)
	cmd.Env = append(os.Environ(), "NETDOCK_REGISTRY_HELPER=1", "NETDOCK_REGISTRY_READY_FILE="+ready)
	if ignoreTerm {
		cmd.Env = append(cmd.Env, "NETDOCK_REGISTRY_IGNORE_TERM=1")
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			return cmd
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper pid %d did not become ready", cmd.Process.Pid)
	return nil
}

func mustRegister(t *testing.T, registry *Registry, pid int, workdir string) *ProcessIdentity {
	t.Helper()
	identity, err := registry.Register(pid, workdir)
	if err != nil {
		t.Fatalf("register pid %d: %v", pid, err)
	}
	return identity
}

func stopHelper(t *testing.T, cmd *exec.Cmd, identity *ProcessIdentity) {
	t.Helper()
	if identity != nil && identity.Alive() {
		if err := identity.Signal(syscall.SIGKILL); err != nil {
			t.Fatalf("stop helper: %v", err)
		}
	}
	_ = cmd.Wait()
}

func TestRegistrySignalReVerifiesMatchingIdentity(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)

	if err := registry.Signal(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	_ = cmd.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for identity.Alive() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if identity.Alive() {
		t.Fatal("the helper survived SIGTERM through a matching identity")
	}
}

func TestRegistryRefusesChangedStartTicks(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	tampered := *identity
	tampered.StartTicks++
	if err := tampered.Signal(syscall.SIGTERM); err == nil {
		t.Fatal("a changed start-ticks identity was signalled")
	}
	if !identity.Alive() {
		t.Fatal("the wrong identity was signalled")
	}
}

func TestRegistryRefusesChangedExecutable(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	tampered := *identity
	tampered.Exe = "/bin/false"
	if err := tampered.Signal(syscall.SIGKILL); err == nil {
		t.Fatal("a changed executable identity was signalled")
	}
	if !identity.Alive() {
		t.Fatal("the wrong identity was signalled")
	}
}

func TestRegistryRefusesChangedBootID(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	tampered := *identity
	tampered.BootID = "not-the-current-boot"
	if err := tampered.Signal(syscall.SIGTERM); err == nil {
		t.Fatal("a changed boot-id identity was signalled")
	}
	if !identity.Alive() {
		t.Fatal("the wrong identity was signalled")
	}
}

func TestRegistryRefusesChangedWorkdir(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	tampered := *identity
	tampered.Workdir = t.TempDir()
	if err := tampered.Signal(syscall.SIGTERM); err == nil {
		t.Fatal("an identity outside the test workdir was signalled")
	}
	if !identity.Alive() {
		t.Fatal("the wrong identity was signalled")
	}
}

func TestRegistryRefusesUnregisteredPID(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	other := &Registry{}
	if err := other.Signal(cmd.Process.Pid, syscall.SIGTERM); err == nil {
		t.Fatal("an unregistered PID was signalled")
	}
	if !identity.Alive() {
		t.Fatal("the helper was signalled through another registry")
	}
}

func TestRegistryRefusesZombie(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var state byte
	for time.Now().Before(deadline) {
		current, err := processState(cmd.Process.Pid)
		if err == nil && current == 'Z' {
			state = current
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if state != 'Z' {
		t.Fatalf("helper did not become a zombie (state %q)", state)
	}
	if identity.Alive() {
		t.Fatal("a zombie was reported alive")
	}
	if err := identity.Signal(syscall.SIGTERM); err == nil {
		t.Fatal("a zombie was signalled")
	}
	_ = cmd.Wait()
}

func TestRegistryRefusesExitedProcess(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill helper: %v", err)
	}
	_ = cmd.Wait()
	if identity.Alive() {
		t.Fatal("a reaped process was reported alive")
	}
	if err := identity.Signal(syscall.SIGTERM); err == nil {
		t.Fatal("a reaped process was signalled")
	}
}

func TestRegistryCleanupRefusesTamperedIdentity(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	registry.mu.Lock()
	registry.items[0].StartTicks++
	registry.mu.Unlock()
	log := registry.Cleanup(workdir)
	if len(log) != 1 || !strings.Contains(log[0], "identity changed") {
		t.Fatalf("cleanup log = %v, want a changed-identity refusal", log)
	}
	if !identity.Alive() {
		t.Fatal("cleanup signalled a changed identity")
	}
}

func TestRegistryRegisterRequiresWorkdirOwnership(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	if _, err := RegisterProcess(cmd.Process.Pid, t.TempDir()); err == nil {
		t.Fatal("a process outside the supplied workdir was registered")
	}
}

func TestRegistryRefusesDisallowedSignal(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	if err := identity.Signal(syscall.SIGINT); err == nil {
		t.Fatal("a signal other than SIGTERM/SIGKILL was sent")
	}
	if !identity.Alive() {
		t.Fatal("the helper was signalled with a disallowed signal")
	}
}

func TestRegistryTerminateUsesSIGTERM(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)

	used, err := registry.Terminate(cmd.Process.Pid, 5*time.Second)
	if err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if used != TerminationSIGTERM {
		t.Fatalf("termination = %s, want %s", used, TerminationSIGTERM)
	}
	_ = cmd.Wait()
	if identity.Alive() {
		t.Fatal("the helper survived Terminate")
	}
}

func TestRegistryTerminateForcesAfterTimeout(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, true)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)

	used, err := registry.Terminate(cmd.Process.Pid, 150*time.Millisecond)
	if err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if used != TerminationSIGKILL {
		t.Fatalf("termination = %s, want %s after the SIGTERM timeout", used, TerminationSIGKILL)
	}
	_ = cmd.Wait()
	if identity.Alive() {
		t.Fatal("the helper survived the forced termination")
	}
}

func TestRegistryTerminateRefusesUnregisteredPID(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	other := &Registry{}
	if _, err := other.Terminate(cmd.Process.Pid, 100*time.Millisecond); err == nil {
		t.Fatal("an unregistered PID was terminated")
	}
	if !identity.Alive() {
		t.Fatal("the helper was terminated through another registry")
	}
}

// TestRegisterRejectsSiblingWorkdirPrefix pins the boundary-safe argv check:
// a sibling path such as "/tmp/x/work-sibling" must not satisfy the target
// "/tmp/x/work" merely because it has the target as a string prefix.
func TestRegisterRejectsSiblingWorkdirPrefix(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "work")
	sibling := filepath.Join(parent, "work-sibling")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatalf("mkdir sibling: %v", err)
	}
	cmd := startRegistryHelper(t, sibling, false)
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	if _, err := RegisterProcess(cmd.Process.Pid, target); err == nil {
		t.Fatal("a sibling path satisfied the workdir prefix check")
	}
}

// TestRegistryMatchesCurrentRejectsReusedIdentity simulates a PID reused by a
// different process incarnation: every identity field change must make the
// recorded identity non-current.
func TestRegistryMatchesCurrentRejectsReusedIdentity(t *testing.T) {
	workdir := t.TempDir()
	cmd := startRegistryHelper(t, workdir, false)
	registry := &Registry{}
	identity := mustRegister(t, registry, cmd.Process.Pid, workdir)
	defer stopHelper(t, cmd, identity)

	if !identity.MatchesCurrent() {
		t.Fatal("the live matching identity is not current")
	}
	cases := []struct {
		name   string
		mutate func(*ProcessIdentity)
	}{
		{"start_ticks", func(p *ProcessIdentity) { p.StartTicks++ }},
		{"executable", func(p *ProcessIdentity) { p.Exe = "/bin/false" }},
		{"boot_id", func(p *ProcessIdentity) { p.BootID = "not-this-boot" }},
		{"workdir", func(p *ProcessIdentity) { p.Workdir = t.TempDir() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tampered := *identity
			tc.mutate(&tampered)
			if tampered.MatchesCurrent() {
				t.Fatal("a reused-PID simulation was reported current")
			}
		})
	}
}
