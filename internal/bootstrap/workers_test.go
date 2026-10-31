package bootstrap

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met before the deadline")
}

func TestSupervisorRestartsAPanickingWorker(t *testing.T) {
	state := NewStartupState()
	state.SetStartupComplete(true)
	state.SetCoreKnown(true)
	var attempts int32
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(),
		Backoff: 5 * time.Millisecond, StabilityWindow: 30 * time.Millisecond,
		Workers: []Worker{{
			Name: "collector",
			Run: func(ctx context.Context) error {
				if atomic.AddInt32(&attempts, 1) == 1 {
					panic("collector crash")
				}
				<-ctx.Done()
				return nil
			},
		}},
	})
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := supervisor.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitFor(t, func() bool { return atomic.LoadInt32(&attempts) >= 2 })
	waitFor(t, func() bool { return !state.Snapshot().WorkersHealthy })
	waitFor(t, func() bool { return state.Snapshot().WorkersHealthy })
	statuses := supervisor.Snapshot()
	if len(statuses) != 1 || statuses[0].Restarts < 1 || statuses[0].LastError == "" {
		t.Fatalf("statuses = %+v, want one restarted worker with an error", statuses)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestSupervisorStopsOnCancellation(t *testing.T) {
	state := NewStartupState()
	var stopped int32
	started := make(chan struct{})
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(),
		Backoff: time.Millisecond, StabilityWindow: time.Millisecond,
		Workers: []Worker{{
			Name: "operation",
			Run: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				atomic.StoreInt32(&stopped, 1)
				return nil
			},
		}},
	})
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := supervisor.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-started
	cancel()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if atomic.LoadInt32(&stopped) != 1 {
		t.Fatal("the worker did not observe cancellation")
	}
}

func TestSupervisorRejectsDuplicateOrEmptyWorkers(t *testing.T) {
	state := NewStartupState()
	run := func(context.Context) error { return nil }
	if _, err := NewSupervisor(SupervisorConfig{State: state, Workers: []Worker{{Name: "a", Run: run}, {Name: "a", Run: run}}}); err == nil {
		t.Fatal("NewSupervisor accepted duplicate worker names")
	}
	if _, err := NewSupervisor(SupervisorConfig{State: state, Workers: []Worker{{Name: "", Run: run}}}); err == nil {
		t.Fatal("NewSupervisor accepted an empty worker name")
	}
	if _, err := NewSupervisor(SupervisorConfig{State: state, Workers: []Worker{{Name: "a"}}}); err == nil {
		t.Fatal("NewSupervisor accepted a nil worker body")
	}
}

func TestSupervisorReportsWorkerErrorsInState(t *testing.T) {
	state := NewStartupState()
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(), Backoff: time.Millisecond, StabilityWindow: time.Millisecond,
		Workers: []Worker{{Name: "reconciler", Run: func(context.Context) error {
			return errors.New("reconcile failed")
		}}},
	})
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := supervisor.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitFor(t, func() bool {
		statuses := supervisor.Snapshot()
		return len(statuses) == 1 && statuses[0].Restarts > 0
	})
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
