package core_test

import (
	"context"
	"errors"
	"testing"

	"netdock/internal/core"
)

// The stubs below are compile-time proof that the domain contracts can be
// implemented outside of the core package, and that the interfaces stay small
// enough to be satisfied by a single adapter.

type stubAdapter struct{}

func (stubAdapter) Identity(context.Context) (core.CoreIdentity, error) {
	return core.CoreIdentity{}, nil
}

func (stubAdapter) Capabilities(context.Context) core.CapabilitySet {
	return core.CapabilitySet{}
}

func (stubAdapter) RenderConfig(context.Context, core.DesiredConfig) (core.RenderedConfig, error) {
	return core.RenderedConfig{}, nil
}

func (stubAdapter) ValidateConfig(context.Context, core.RenderedConfig) (core.ValidationReport, error) {
	return core.ValidationReport{}, nil
}

func (stubAdapter) InspectRuntime(context.Context) (core.RuntimeSnapshot, error) {
	return core.RuntimeSnapshot{}, nil
}

type stubUserManager struct{}

func (stubUserManager) ListRuntimeUsers(context.Context, string) ([]core.RuntimeUser, error) {
	return nil, nil
}

func (stubUserManager) AddRuntimeUser(context.Context, string, core.RuntimeUser) error { return nil }

func (stubUserManager) RemoveRuntimeUser(context.Context, string, string) error { return nil }

type stubCounterReader struct{}

func (stubCounterReader) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{}, nil
}

type stubActivator struct{}

func (stubActivator) Activate(context.Context, core.ActivationRequest) (core.ActivationResult, error) {
	return core.ActivationResult{}, nil
}

func (stubActivator) Rollback(context.Context, core.RollbackRequest) (core.ActivationResult, error) {
	return core.ActivationResult{}, nil
}

type stubProcessController struct{}

func (stubProcessController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{}, nil
}

func (stubProcessController) Restart(context.Context) error { return nil }

var (
	_ core.CoreAdapter          = stubAdapter{}
	_ core.RuntimeObserver      = stubAdapter{}
	_ core.RuntimeUserManager   = stubUserManager{}
	_ core.TrafficCounterReader = stubCounterReader{}
	_ core.ConfigActivator      = stubActivator{}
	_ core.ProcessController    = stubProcessController{}
)

func TestErrorExposesItsClass(t *testing.T) {
	err := &core.Error{Class: core.ErrAlreadyExists, Op: "AddRuntimeUser", Detail: "duplicate"}

	if !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("errors.Is did not match the class: %v", err)
	}
	if got := core.ClassOf(err); got != core.ErrAlreadyExists {
		t.Fatalf("ClassOf = %v, want %v", got, core.ErrAlreadyExists)
	}
	if got := core.ClassOf(nil); got != nil {
		t.Fatalf("ClassOf(nil) = %v, want nil", got)
	}
}

func TestClassOfUnwrapsNestedErrors(t *testing.T) {
	inner := &core.Error{Class: core.ErrUnavailable, Op: "ReadUserCounters"}
	wrapped := errors.Join(errors.New("context"), inner)

	if got := core.ClassOf(wrapped); got != core.ErrUnavailable {
		t.Fatalf("ClassOf = %v, want %v", got, core.ErrUnavailable)
	}
}

func TestCredentialMaterialRedactionDropsTheSecret(t *testing.T) {
	credential := core.CredentialMaterial{
		Protocol: core.ProtocolTrojan,
		Secret:   "super-secret-password",
	}

	redacted := credential.Redacted()
	if redacted.Secret != "" {
		t.Fatalf("redacted credential still carries a secret: %q", redacted.Secret)
	}
	if redacted.Protocol != core.ProtocolTrojan {
		t.Fatalf("redacted credential lost the protocol: %q", redacted.Protocol)
	}
	if credential.Secret == "" {
		t.Fatal("Redacted mutated the receiver")
	}
}
