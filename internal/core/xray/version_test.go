package xray

import (
	"context"
	"errors"
	"testing"

	"netdock/internal/core"
)

// staticProbe reports a fixed core version.
type staticProbe struct {
	version string
	err     error
}

func (p staticProbe) CoreVersion(context.Context) (string, error) {
	return p.version, p.err
}

func TestVersionGateAcceptsThePinnedVersion(t *testing.T) {
	adapter, err := New(Config{
		CoreVersion:         SupportedCoreVersion,
		AllowedCoreVersions: []string{SupportedCoreVersion},
		VersionProbe:        staticProbe{version: SupportedCoreVersion},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	identity, err := adapter.Identity(context.Background())
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if identity.Version != SupportedCoreVersion {
		t.Fatalf("Version = %q, want %q", identity.Version, SupportedCoreVersion)
	}
}

func TestVersionGateRejectsAnObservedVersionThatIsNotAllowed(t *testing.T) {
	_, err := New(Config{
		AllowedCoreVersions: []string{SupportedCoreVersion},
		VersionProbe:        staticProbe{version: "25.1.0"},
	})
	if err == nil {
		t.Fatal("New with an unexpected core version succeeded, want a rejection")
	}
	if !errors.Is(err, core.ErrVersionMismatch) {
		t.Fatalf("error = %v, want %v", err, core.ErrVersionMismatch)
	}
}

func TestVersionGateRejectsAFailingProbe(t *testing.T) {
	_, err := New(Config{
		VersionProbe: staticProbe{err: errors.New("cannot run the core binary")},
	})
	if !errors.Is(err, core.ErrVersionMismatch) {
		t.Fatalf("error = %v, want %v", err, core.ErrVersionMismatch)
	}
}

func TestVersionGateHonoursAnExplicitAllowList(t *testing.T) {
	_, err := New(Config{
		CoreVersion:         "26.10.21",
		AllowedCoreVersions: []string{"26.10.21", "26.10.22"},
		VersionProbe:        staticProbe{version: "26.10.21"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
}

func TestVersionGateRejectsAVersionOutsideTheAllowList(t *testing.T) {
	_, err := New(Config{
		CoreVersion:         "26.10.22",
		AllowedCoreVersions: []string{"26.10.21"},
	})
	if !errors.Is(err, core.ErrVersionMismatch) {
		t.Fatalf("error = %v, want %v", err, core.ErrVersionMismatch)
	}
}

// TestVersionGateRejectsAMissingProbe pins the P1.3 fail-closed rule: an
// unobservable version is never treated as validated.
func TestVersionGateRejectsAMissingProbe(t *testing.T) {
	_, err := New(Config{})
	if !errors.Is(err, core.ErrVersionMismatch) {
		t.Fatalf("New without a version probe error = %v, want %v", err, core.ErrVersionMismatch)
	}
}
