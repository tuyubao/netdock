package e2esupervisor

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestXrayProcessHelper stands in for the Xray binary in the supervisor unit
// tests. It recognizes marker arguments after "--" and then blocks until it
// is signalled.
func TestXrayProcessHelper(t *testing.T) {
	opts := parseSupervisorHelperArgs(os.Args)
	if opts.workdir == "" {
		return
	}
	if opts.ignoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	if opts.ready != "" {
		_ = os.WriteFile(opts.ready, []byte("ready\n"), 0o600)
	}
	for {
		time.Sleep(time.Second)
	}
}

type supervisorHelperOptions struct {
	workdir    string
	config     string
	ready      string
	ignoreTerm bool
}

func parseSupervisorHelperArgs(args []string) supervisorHelperOptions {
	var opts supervisorHelperOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--supervisor-helper-workdir":
			if i+1 < len(args) {
				opts.workdir = args[i+1]
				i++
			}
		case "--supervisor-helper-config":
			if i+1 < len(args) {
				opts.config = args[i+1]
				i++
			}
		case "--supervisor-helper-ready":
			if i+1 < len(args) {
				opts.ready = args[i+1]
				i++
			}
		case "--supervisor-helper-ignore-term":
			opts.ignoreTerm = true
		}
	}
	return opts
}

func supervisorHelperArgs(workdir, config, ready string, ignoreTerm bool) []string {
	args := []string{
		"-test.run=^TestXrayProcessHelper$", "--",
		"--supervisor-helper-workdir", workdir,
		"--supervisor-helper-config", config,
		"--supervisor-helper-ready", ready,
	}
	if ignoreTerm {
		args = append(args, "--supervisor-helper-ignore-term")
	}
	return args
}

type xrayTestEnv struct {
	x       *Xray
	workdir string
	config  string
	ready   string
}

func newXrayTestEnv(t *testing.T, ignoreTerm bool) *xrayTestEnv {
	t.Helper()
	workdir := t.TempDir()
	config := filepath.Join(workdir, "config.json")
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ready := filepath.Join(workdir, "helper-ready")
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	x := New(binary, config, filepath.Join(workdir, "xray.log"), filepath.Join(workdir, "xray.pid"), workdir)
	x.args = supervisorHelperArgs(workdir, config, ready, ignoreTerm)
	x.stopTimeout = 200 * time.Millisecond
	env := &xrayTestEnv{x: x, workdir: workdir, config: config, ready: ready}
	t.Cleanup(env.cleanup)
	return env
}

func (e *xrayTestEnv) start(t *testing.T) *ProcessIdentity {
	t.Helper()
	if err := e.x.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	e.waitReady(t)
	return e.identity(t)
}

func (e *xrayTestEnv) waitReady(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(e.ready); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper did not become ready")
}

func (e *xrayTestEnv) identity(t *testing.T) *ProcessIdentity {
	t.Helper()
	e.x.mu.Lock()
	defer e.x.mu.Unlock()
	if e.x.identity == nil {
		t.Fatal("supervisor has no registered identity")
	}
	copy := *e.x.identity
	return &copy
}

func (e *xrayTestEnv) setIdentity(identity *ProcessIdentity) {
	e.x.mu.Lock()
	e.x.identity = identity
	e.x.mu.Unlock()
}

func (e *xrayTestEnv) cleanup() {
	e.x.mu.Lock()
	identity := e.x.identity
	e.x.mu.Unlock()
	if identity != nil && identity.Alive() {
		_ = identity.Signal(syscall.SIGKILL)
	}
}

func (e *xrayTestEnv) recordSignals() *[]syscall.Signal {
	signals := &[]syscall.Signal{}
	e.x.mu.Lock()
	e.x.onSignal = func(sig syscall.Signal) {
		*signals = append(*signals, sig)
	}
	e.x.mu.Unlock()
	return signals
}

// TestXrayStopRefusesChangedIdentity covers every field of the registered
// identity: Stop must fail closed and send no signal when any one changes.
func TestXrayStopRefusesChangedIdentity(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ProcessIdentity, string)
	}{
		{"start_ticks", func(p *ProcessIdentity, _ string) { p.StartTicks++ }},
		{"executable", func(p *ProcessIdentity, _ string) { p.Exe = "/bin/false" }},
		{"boot_id", func(p *ProcessIdentity, _ string) { p.BootID = "not-this-boot" }},
		{"workdir", func(p *ProcessIdentity, other string) { p.Workdir = other }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newXrayTestEnv(t, false)
			original := env.start(t)
			tampered := *original
			tc.mutate(&tampered, t.TempDir())
			env.setIdentity(&tampered)
			t.Cleanup(func() { env.setIdentity(original) })
			signals := env.recordSignals()

			if err := env.x.Stop(); err == nil {
				t.Fatal("Stop accepted a changed identity")
			}
			if len(*signals) != 0 {
				t.Fatalf("signals = %v, want none for a changed identity", *signals)
			}
			if !original.Alive() {
				t.Fatal("the changed identity was signalled")
			}
			env.setIdentity(original)
			if err := env.x.Stop(); err != nil {
				t.Fatalf("cleanup Stop: %v", err)
			}
		})
	}
}

func TestXrayStopSendsSIGKILLAfterSIGTERMTimeout(t *testing.T) {
	env := newXrayTestEnv(t, true) // helper ignores SIGTERM
	original := env.start(t)
	signals := env.recordSignals()
	env.x.mu.Lock()
	env.x.stopTimeout = 150 * time.Millisecond
	env.x.mu.Unlock()

	if err := env.x.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if len(*signals) != 2 || (*signals)[0] != syscall.SIGTERM || (*signals)[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want [SIGTERM SIGKILL]", *signals)
	}
	if original.Alive() {
		t.Fatal("the helper survived the forced termination")
	}
}

func TestXrayRestartRegistersADifferentIdentity(t *testing.T) {
	env := newXrayTestEnv(t, false)
	old := env.start(t)
	if err := os.Remove(env.ready); err != nil {
		t.Fatalf("remove ready marker: %v", err)
	}
	if err := env.x.Restart(context.Background()); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	env.waitReady(t)
	current := env.identity(t)

	if old.PID == current.PID || old.StartTicks == current.StartTicks {
		t.Fatalf("restart kept the old identity: %+v -> %+v", old, current)
	}
	if old.SameProcess(current) {
		t.Fatal("Restart produced the same full identity")
	}
	if old.Exe != current.Exe || old.BootID != current.BootID || old.Workdir != current.Workdir {
		t.Fatalf("restart changed pinned fields: %+v -> %+v", old, current)
	}
	if old.Alive() {
		t.Fatal("the old identity is still alive after Restart")
	}
	if !current.Alive() {
		t.Fatal("the new identity is not alive after Restart")
	}
	if err := env.x.Stop(); err != nil {
		t.Fatalf("Stop after Restart: %v", err)
	}
}

func TestXrayAdoptRejectsAProcessOutsideTheTestWorkdir(t *testing.T) {
	env := newXrayTestEnv(t, false) // supervisor config, but not started
	otherWorkdir := t.TempDir()
	otherConfig := filepath.Join(otherWorkdir, "config.json")
	if err := os.WriteFile(otherConfig, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write other config: %v", err)
	}
	ready := filepath.Join(otherWorkdir, "helper-ready")
	cmd := startRawXrayHelper(t, otherWorkdir, otherConfig, ready, false)
	otherIdentity, err := RegisterProcess(cmd.Process.Pid, otherWorkdir)
	if err != nil {
		t.Fatalf("register other helper: %v", err)
	}

	if err := env.x.Adopt(cmd.Process.Pid); err == nil {
		t.Fatal("Adopt accepted a process outside the test workdir")
	}
	if !otherIdentity.Alive() {
		t.Fatal("Adopt signalled the rejected process")
	}
}

func TestXrayAdoptRegistersTheFullIdentity(t *testing.T) {
	env := newXrayTestEnv(t, false)
	cmd := startRawXrayHelper(t, env.workdir, env.config, env.ready, false)
	if err := env.x.Adopt(cmd.Process.Pid); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	identity := env.identity(t)
	if identity.PID != cmd.Process.Pid || !identity.Alive() {
		t.Fatalf("adopted identity = %+v, want pid %d alive", identity, cmd.Process.Pid)
	}
	if err := env.x.Stop(); err != nil {
		t.Fatalf("Stop adopted process: %v", err)
	}
}

func startRawXrayHelper(t *testing.T, workdir, config, ready string, ignoreTerm bool) *exec.Cmd {
	t.Helper()
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	logFile, err := os.OpenFile(filepath.Join(workdir, "raw-helper.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open helper log: %v", err)
	}
	cmd := exec.Command(binary, supervisorHelperArgs(workdir, config, ready, ignoreTerm)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start raw helper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logFile.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			return cmd
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("raw helper pid %d did not become ready", cmd.Process.Pid)
	return nil
}

// TestXrayStatusAndProbeRejectReusedIdentity ensures Status and Probe never
// report a PID reused by another process incarnation as the supervised core.
func TestXrayStatusAndProbeRejectReusedIdentity(t *testing.T) {
	env := newXrayTestEnv(t, false)
	original := env.start(t)
	tampered := *original
	tampered.StartTicks++
	env.setIdentity(&tampered)
	t.Cleanup(func() { env.setIdentity(original) })

	status, err := env.x.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Running {
		t.Fatal("Status reported a reused-PID identity as running")
	}
	probe, err := env.x.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if probe.PID != 0 || probe.StartTicks != 0 {
		t.Fatalf("Probe returned a reused-PID identity: %+v", probe)
	}

	env.setIdentity(original)
	if err := env.x.Stop(); err != nil {
		t.Fatalf("cleanup Stop: %v", err)
	}
}
