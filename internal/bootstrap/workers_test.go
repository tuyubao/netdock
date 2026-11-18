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

func TestRemoteUserApplyLoopsAreInteractive(t *testing.T) {
	if remoteControlLoopInterval > 250*time.Millisecond {
		t.Fatalf("remoteControlLoopInterval = %s, want at most 250ms", remoteControlLoopInterval)
	}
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
	if statuses[0].LastExit != "PANIC" {
		t.Fatalf("LastExit = %s, want PANIC", statuses[0].LastExit)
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

// A worker that keeps returning errors is never healthy, even after several
// stability windows: recovery requires a stable execution.
func TestSupervisorContinuousErrorsStayUnhealthy(t *testing.T) {
	state := NewStartupState()
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(), Backoff: time.Millisecond, StabilityWindow: 20 * time.Millisecond,
		Workers: []Worker{{Name: "collector", Run: func(context.Context) error {
			return errors.New("still failing")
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
	time.Sleep(150 * time.Millisecond)
	if state.Snapshot().WorkersHealthy {
		t.Fatal("a continuously failing worker was reported healthy")
	}
	statuses := supervisor.Snapshot()
	if len(statuses) != 1 || statuses[0].Healthy {
		t.Fatalf("statuses = %+v, want unhealthy", statuses)
	}
	if statuses[0].LastExit != "ERROR" {
		t.Fatalf("LastExit = %s, want ERROR", statuses[0].LastExit)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// Recovery only happens after the restarted worker has run stably.
func TestSupervisorRecoversOnlyAfterAStableRun(t *testing.T) {
	state := NewStartupState()
	var attempts int32
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(), Backoff: 2 * time.Millisecond, StabilityWindow: 25 * time.Millisecond,
		Workers: []Worker{{Name: "reconciler", Run: func(ctx context.Context) error {
			if atomic.AddInt32(&attempts, 1) <= 2 {
				return errors.New("transient failure")
			}
			<-ctx.Done()
			return nil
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
	if state.Snapshot().WorkersHealthy {
		t.Fatal("workers are healthy before any stable run")
	}
	waitFor(t, func() bool { return atomic.LoadInt32(&attempts) >= 3 })
	waitFor(t, func() bool { return state.Snapshot().WorkersHealthy })
	statuses := supervisor.Snapshot()
	if len(statuses) != 1 || statuses[0].Restarts < 2 || !statuses[0].Healthy {
		t.Fatalf("statuses = %+v, want restarted and healthy", statuses)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := supervisor.Snapshot()[0].LastExit; got != "STOPPED" {
		t.Fatalf("LastExit after Stop = %s, want STOPPED", got)
	}
}

// Every worker (panicking, erroring, and blocking) exits within the stop
// deadline; shutdown is bounded.
func TestSupervisorStopsAllWorkersWithinTheDeadline(t *testing.T) {
	state := NewStartupState()
	var attempts int32
	makeWorker := func(name string, fn func(context.Context) error) Worker {
		return Worker{Name: name, Run: fn}
	}
	supervisor, err := NewSupervisor(SupervisorConfig{
		State: state, Logger: discardLogger(), Backoff: time.Millisecond, StabilityWindow: 5 * time.Millisecond,
		Workers: []Worker{
			makeWorker("panic", func(context.Context) error { panic("boom") }),
			makeWorker("error", func(context.Context) error {
				atomic.AddInt32(&attempts, 1)
				return errors.New("fail")
			}),
			makeWorker("block-a", func(ctx context.Context) error { <-ctx.Done(); return nil }),
			makeWorker("block-b", func(ctx context.Context) error { <-ctx.Done(); return nil }),
		},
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
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := supervisor.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for _, status := range supervisor.Snapshot() {
		if status.Running {
			t.Fatalf("worker %s is still running after Stop", status.Name)
		}
	}
}
