package process

import (
	"context"
	"errors"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/traffic"
)

// fakeFiles serves /proc content from a map.
type fakeFiles struct {
	files map[string]string
}

func (f *fakeFiles) ReadFile(name string) ([]byte, error) {
	content, ok := f.files[name]
	if !ok {
		return nil, errors.New("no such file")
	}
	return []byte(content), nil
}

// fakeRunner records fixed argv calls.
type fakeRunner struct {
	out   []byte
	err   error
	block bool

	name string
	args []string
}

func (r *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.name = name
	r.args = append([]string(nil), args...)
	if r.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.out, r.err
}

// statLine builds a /proc/<pid>/stat line whose 22nd field is starttime.
func statLine(pid int64, comm string, starttime string) string {
	fields := []string{
		"S", "1", "2", "3", "0", "-1", "4194560", "100", "0", "0", "0",
		"5", "3", "0", "0", "20", "0", "1", "0", starttime, "1000", "100",
	}
	line := "4242 (" + comm + ") "
	for i, field := range fields {
		if i > 0 {
			line += " "
		}
		line += field
	}
	_ = pid
	return line + "\n"
}

func testIdentityReader(t *testing.T, files *fakeFiles, runner *fakeRunner) *SystemdIdentityReader {
	t.Helper()
	reader, err := NewSystemdIdentityReader(IdentityReaderConfig{
		Runner: runner, Files: files, Timeout: time.Second,
		Now: func() time.Time { return time.Unix(1_700_000_000, 0) },
	})
	if err != nil {
		t.Fatalf("NewSystemdIdentityReader: %v", err)
	}
	return reader
}

func TestIdentityReadsPIDAndProcessStartTime(t *testing.T) {
	runner := &fakeRunner{out: []byte("4242\n")}
	files := &fakeFiles{files: map[string]string{
		"/proc/4242/stat":                 statLine(4242, "xray worker (x86)", "12345"),
		"/proc/uptime":                    "1000.50 0.00\n",
		"/proc/sys/kernel/random/boot_id": "boot-4242\n",
	}}
	reader := testIdentityReader(t, files, runner)

	identity, err := reader.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if identity.PID != 4242 {
		t.Fatalf("PID = %d, want 4242", identity.PID)
	}
	// starttime 12345 ticks at USER_HZ=100 is 123.45 s after boot; uptime
	// is 1000.50 s, so the process started 877.05 s ago.
	want := time.Unix(1_700_000_000, 0).Add(-877050 * time.Millisecond)
	if !identity.StartedAt.Equal(want) {
		t.Fatalf("StartedAt = %v, want %v", identity.StartedAt, want)
	}
	if identity.UptimeSeconds != 877 {
		t.Fatalf("UptimeSeconds = %d, want 877", identity.UptimeSeconds)
	}
	wantArgs := []string{"show", "xray.service", "--property=MainPID", "--value", "--no-pager"}
	if runner.name != "systemctl" || len(runner.args) != len(wantArgs) {
		t.Fatalf("ran %q %v, want systemctl %v", runner.name, runner.args, wantArgs)
	}
	for i := range wantArgs {
		if runner.args[i] != wantArgs[i] {
			t.Fatalf("argv = %v, want %v", runner.args, wantArgs)
		}
	}
}

func TestIdentityReturnsUnknownForAnInactiveUnit(t *testing.T) {
	runner := &fakeRunner{out: []byte("0\n")}
	files := &fakeFiles{files: map[string]string{}}
	reader := testIdentityReader(t, files, runner)

	identity, err := reader.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if identity.PID != 0 || !identity.StartedAt.IsZero() {
		t.Fatalf("identity = %+v, want the zero identity", identity)
	}
}

func TestIdentityFailsClosedOnAnUnreadableProcess(t *testing.T) {
	runner := &fakeRunner{out: []byte("4242\n")}
	files := &fakeFiles{files: map[string]string{
		"/proc/uptime": "1000.50 0.00\n",
	}}
	reader := testIdentityReader(t, files, runner)

	if _, err := reader.Probe(context.Background()); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Probe error = %v, want %v", err, core.ErrUnavailable)
	}
}

func TestIdentityFailsClosedOnAMalformedStat(t *testing.T) {
	runner := &fakeRunner{out: []byte("4242\n")}
	files := &fakeFiles{files: map[string]string{
		"/proc/4242/stat": "4242 (xray) S 1\n",
		"/proc/uptime":    "1000.50 0.00\n",
	}}
	reader := testIdentityReader(t, files, runner)

	if _, err := reader.Probe(context.Background()); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Probe error = %v, want %v", err, core.ErrUnavailable)
	}
}

func TestIdentityFailsClosedOnAMalformedPID(t *testing.T) {
	runner := &fakeRunner{out: []byte("not-a-pid\n")}
	files := &fakeFiles{files: map[string]string{}}
	reader := testIdentityReader(t, files, runner)

	if _, err := reader.Probe(context.Background()); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Probe error = %v, want %v", err, core.ErrUnavailable)
	}
}

// The real identity reader is the Task 8 process probe: compile-time proof.
var _ traffic.ProcessIdentityProbe = (*SystemdIdentityReader)(nil)

// TestIdentityFeedsTheEpochManager proves the integration: a PID change is
// observed as a process restart, so the collector opens a new epoch.
func TestIdentityFeedsTheEpochManager(t *testing.T) {
	db := newProcessTestDB(t)
	insertProcessNode(t, db, "node-1")
	runner := &fakeRunner{out: []byte("4242\n")}
	files := &fakeFiles{files: map[string]string{
		"/proc/4242/stat":                 statLine(4242, "xray", "12345"),
		"/proc/uptime":                    "1000.50 0.00\n",
		"/proc/sys/kernel/random/boot_id": "boot-4242\n",
	}}
	reader := testIdentityReader(t, files, runner)
	manager, err := traffic.NewEpochManager(traffic.NewRepository(db), discardLogger())
	if err != nil {
		t.Fatalf("NewEpochManager: %v", err)
	}

	identity, err := reader.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	epoch, err := manager.Observe(context.Background(), "node-1", identity, false, false)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	// The core restarted: a new PID and start time.
	runner.out = []byte("5252\n")
	files.files["/proc/5252/stat"] = statLine(5252, "xray", "23456")
	next, err := reader.Probe(context.Background())
	if err != nil {
		t.Fatalf("second Probe: %v", err)
	}
	epoch2, err := manager.Observe(context.Background(), "node-1", next, false, false)
	if err != nil {
		t.Fatalf("second Observe: %v", err)
	}
	if epoch2.ID == epoch.ID {
		t.Fatal("a PID change did not open a new epoch")
	}
	if epoch2.Reason != "RESTART" {
		t.Fatalf("epoch reason = %s, want RESTART", epoch2.Reason)
	}
}

// TestIdentityUsesRawStartTicksAndBootID pins the wall-clock-independent
// identity: the raw /proc starttime ticks and the boot id define the
// process identity, so a system clock adjustment cannot look like a
// restart.
func TestIdentityUsesRawStartTicksAndBootID(t *testing.T) {
	runner := &fakeRunner{out: []byte("4242\n")}
	files := &fakeFiles{files: map[string]string{
		"/proc/4242/stat":                 statLine(4242, "xray", "12345"),
		"/proc/uptime":                    "1000.50 0.00\n",
		"/proc/sys/kernel/random/boot_id": "6f1c0a3e-aaaa-bbbb-cccc-0123456789ab\n",
	}}
	first := testIdentityReader(t, files, runner)
	id1, err := first.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if id1.StartTicks != 12345 {
		t.Fatalf("StartTicks = %d, want the raw 12345", id1.StartTicks)
	}
	if id1.BootID != "6f1c0a3e-aaaa-bbbb-cccc-0123456789ab" {
		t.Fatalf("BootID = %q, want the boot id", id1.BootID)
	}

	// The wall clock moved forward by an hour; the identity fields must not.
	second, err := NewSystemdIdentityReader(IdentityReaderConfig{
		Runner: runner, Files: files, Timeout: time.Second,
		Now: func() time.Time { return time.Unix(1_700_003_600, 0) },
	})
	if err != nil {
		t.Fatalf("NewSystemdIdentityReader: %v", err)
	}
	id2, err := second.Probe(context.Background())
	if err != nil {
		t.Fatalf("second Probe: %v", err)
	}
	if id2.StartTicks != id1.StartTicks || id2.BootID != id1.BootID {
		t.Fatalf("identity changed with the wall clock: %+v vs %+v", id2, id1)
	}
}
