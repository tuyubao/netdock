package process

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBinaryVersionProbeParsesTheVersionOutput(t *testing.T) {
	runner := &fakeRunner{out: []byte("Xray 26.10.21 (Xray, Penetrates Everything.) 1b1647c (go1.27.3 linux/amd64)\nA unified platform for anti-censorship.\n")}
	probe, err := NewBinaryVersionProbe(VersionProbeConfig{BinaryPath: "/usr/local/bin/xray", Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewBinaryVersionProbe: %v", err)
	}
	version, err := probe.CoreVersion(context.Background())
	if err != nil {
		t.Fatalf("CoreVersion: %v", err)
	}
	if version != "26.10.21" {
		t.Fatalf("version = %q, want 26.10.21", version)
	}
	if runner.name != "/usr/local/bin/xray" || len(runner.args) != 1 || runner.args[0] != "version" {
		t.Fatalf("ran %q %v, want <binary> [version]", runner.name, runner.args)
	}
}

// An output that does not carry a parseable version is an unobservable
// version: the gate must fail closed.
func TestBinaryVersionProbeFailsClosedOnUnparsableOutput(t *testing.T) {
	runner := &fakeRunner{out: []byte("something completely different\n")}
	probe, err := NewBinaryVersionProbe(VersionProbeConfig{BinaryPath: "/usr/local/bin/xray", Runner: runner, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewBinaryVersionProbe: %v", err)
	}
	if _, err := probe.CoreVersion(context.Background()); err == nil {
		t.Fatal("CoreVersion succeeded on unparsable output")
	}
}

func TestBinaryVersionProbeTimesOut(t *testing.T) {
	runner := &fakeRunner{block: true}
	probe, err := NewBinaryVersionProbe(VersionProbeConfig{BinaryPath: "/usr/local/bin/xray", Runner: runner, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewBinaryVersionProbe: %v", err)
	}
	if _, err := probe.CoreVersion(context.Background()); err == nil {
		t.Fatal("CoreVersion succeeded despite the timeout")
	}
}

func TestBinaryVersionProbeRejectsRelativeBinaryPaths(t *testing.T) {
	if _, err := NewBinaryVersionProbe(VersionProbeConfig{BinaryPath: "xray", Runner: &fakeRunner{}}); err == nil {
		t.Fatal("NewBinaryVersionProbe accepted a relative binary path")
	}
}

var _ = errors.Is
