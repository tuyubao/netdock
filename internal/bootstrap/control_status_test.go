package bootstrap

import (
	"context"
	"testing"
	"time"

	"netdock/internal/operations"
)

func TestControlSystemStatusCachesHostObservation(t *testing.T) {
	now := time.Unix(100, 0)
	calls := 0
	status := &controlSystemStatus{
		now: func() time.Time { return now },
		observeHost: func(context.Context) operations.HostState {
			calls++
			return operations.HostState{Available: true, ObservedAtMs: now.UnixMilli()}
		},
	}
	first := status.cachedHost(context.Background())
	second := status.cachedHost(context.Background())
	if calls != 1 {
		t.Fatalf("host observations=%d, want 1", calls)
	}
	if !first.Available || second.ObservedAtMs != first.ObservedAtMs {
		t.Fatalf("cached hosts differ: first=%+v second=%+v", first, second)
	}
	now = now.Add(controlHostCacheTTL + time.Millisecond)
	status.cachedHost(context.Background())
	if calls != 2 {
		t.Fatalf("host observations after expiry=%d, want 2", calls)
	}
}
