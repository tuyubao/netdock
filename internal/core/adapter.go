package core

import "context"

// CoreAdapter is the contract of a proxy core.
//
// The interface is split into an observing part and a rendering part on
// purpose: a core may support dynamic user mutation and traffic collection
// without supporting a deterministic configuration renderer.
type CoreAdapter interface {
	RuntimeObserver

	// RenderConfig turns a desired configuration into a core specific one.
	RenderConfig(ctx context.Context, desired DesiredConfig) (RenderedConfig, error)
	// ValidateConfig checks a candidate configuration before it is
	// activated.
	ValidateConfig(ctx context.Context, candidate RenderedConfig) (ValidationReport, error)
	// InspectRuntime returns an authoritative view of the running core.
	InspectRuntime(ctx context.Context) (RuntimeSnapshot, error)
}

// RuntimeObserver is the part of CoreAdapter that only observes the running
// core. It never changes the state of the core.
type RuntimeObserver interface {
	// Identity returns the identity of the core the adapter is talking to.
	Identity(ctx context.Context) (CoreIdentity, error)
	// Capabilities declares what the core supports.
	Capabilities(ctx context.Context) CapabilitySet
}

// RuntimeUserManager manages the users of a running core.
//
// ListRuntimeUsers returns an authoritative list: when the core cannot give a
// complete view the call fails with ErrIncompleteRuntimeView instead of
// returning a partial list, so that a partial list is never mistaken for an
// empty set.
type RuntimeUserManager interface {
	// ListRuntimeUsers lists the users of an inbound.
	ListRuntimeUsers(ctx context.Context, inboundTag string) ([]RuntimeUser, error)
	// AddRuntimeUser adds a user to an inbound.
	AddRuntimeUser(ctx context.Context, inboundTag string, user RuntimeUser) error
	// RemoveRuntimeUser removes a user from an inbound.
	RemoveRuntimeUser(ctx context.Context, inboundTag, runtimeKey string) error
}

// TrafficCounterReader reads the traffic counters of a running core.
type TrafficCounterReader interface {
	// ReadUserCounters reads the per user, per direction traffic counters.
	ReadUserCounters(ctx context.Context) (CounterSnapshot, error)
}

// ConfigActivator activates and rolls back core configurations.
type ConfigActivator interface {
	// Activate makes a revision the active configuration.
	Activate(ctx context.Context, request ActivationRequest) (ActivationResult, error)
	// Rollback makes a previous revision the active configuration again.
	Rollback(ctx context.Context, request RollbackRequest) (ActivationResult, error)
}

// ProcessController controls the core process. It is a controlled system
// capability and is not part of the protobuf adapter.
type ProcessController interface {
	// Status reports the state of the process.
	Status(ctx context.Context) (ProcessStatus, error)
	// Restart restarts the process.
	Restart(ctx context.Context) error
}
