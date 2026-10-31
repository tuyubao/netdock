package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Worker is one long-running supervised loop. It must return when its
// context is cancelled; returning earlier is treated as a crash and the
// supervisor restarts it with bounded backoff.
type Worker struct {
	// Name identifies the worker in status and logs.
	Name string
	// Run is the loop body.
	Run func(ctx context.Context) error
}

// WorkerStatus is the observable state of one worker.
type WorkerStatus struct {
	Name      string
	Running   bool
	Restarts  int
	LastError string
	// Healthy reports a continuous stable run since the last failure. It is
	// set only after the worker has actually executed for the stability
	// window; a worker that keeps returning errors never becomes healthy.
	//
	// Contract: Healthy means "the worker loop is running stably"; it does
	// NOT mean the most recent business operation (a traffic sample, a
	// reconcile pass, a deployment recovery) succeeded. Business success is
	// reported separately by component readiness (StatsService), deployment
	// state and traffic gaps, and readiness must not be read as sampling
	// success.
	Healthy bool
	// LastExit distinguishes PANIC, ERROR and STOPPED exits.
	LastExit string

	attempt uint64
}

// SupervisorConfig configures a Supervisor.
type SupervisorConfig struct {
	Workers         []Worker
	State           *StartupState
	Logger          *slog.Logger
	Backoff         time.Duration
	MaxBackoff      time.Duration
	StabilityWindow time.Duration
}

// Supervisor runs workers with panic isolation and restart. A worker crash
// never terminates the process, never stops Xray, and never closes the HTTP
// liveness endpoint; it only lowers readiness until the worker has run
// stably again.
type Supervisor struct {
	cfg      SupervisorConfig
	mu       sync.Mutex
	statuses map[string]*WorkerStatus
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	started  bool
	stopped  bool
}

// NewSupervisor returns a supervisor.
func NewSupervisor(cfg SupervisorConfig) (*Supervisor, error) {
	if len(cfg.Workers) == 0 {
		return nil, errors.New("bootstrap: at least one worker is required")
	}
	seen := map[string]bool{}
	for _, worker := range cfg.Workers {
		if worker.Name == "" {
			return nil, errors.New("bootstrap: worker name is required")
		}
		if worker.Run == nil {
			return nil, fmt.Errorf("bootstrap: worker %q has no body", worker.Name)
		}
		if seen[worker.Name] {
			return nil, fmt.Errorf("bootstrap: duplicate worker %q", worker.Name)
		}
		seen[worker.Name] = true
	}
	if cfg.State == nil {
		cfg.State = NewStartupState()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = 250 * time.Millisecond
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 30 * time.Second
	}
	if cfg.StabilityWindow <= 0 {
		cfg.StabilityWindow = 10 * time.Second
	}
	return &Supervisor{cfg: cfg, statuses: map[string]*WorkerStatus{}}, nil
}

// Start launches every worker. It does not block.
func (s *Supervisor) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("bootstrap: supervisor already started")
	}
	if s.stopped {
		return errors.New("bootstrap: supervisor already stopped")
	}
	s.started = true
	childCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	// Workers are not healthy until they have run stably; a worker that
	// fails immediately must never produce a ready window.
	s.cfg.State.SetWorkersHealthy(false)
	for _, worker := range s.cfg.Workers {
		status := &WorkerStatus{Name: worker.Name, Running: true, LastExit: "STARTED"}
		s.statuses[worker.Name] = status
		s.wg.Add(1)
		go s.runWorker(childCtx, worker, status)
	}
	return nil
}

// runWorker supervises one loop with panic recovery and bounded backoff.
func (s *Supervisor) runWorker(ctx context.Context, worker Worker, status *WorkerStatus) {
	defer s.wg.Done()
	backoff := s.cfg.Backoff
	for {
		if ctx.Err() != nil {
			s.finish(status)
			return
		}
		s.mu.Lock()
		status.attempt++
		attempt := status.attempt
		status.Running = true
		s.mu.Unlock()

		// Health is earned by a real stable run, not by a timer after a
		// failure: the timer only fires if this attempt is still running.
		stable := time.AfterFunc(s.cfg.StabilityWindow, func() {
			s.markStable(worker.Name, attempt)
		})
		startedAt := time.Now()
		err, panicked := safeRunWorker(ctx, worker.Run)
		stable.Stop()
		if ctx.Err() != nil {
			s.finish(status)
			return
		}
		if err == nil {
			err = errors.New("worker returned unexpectedly")
		}
		kind := "ERROR"
		if panicked {
			kind = "PANIC"
		}
		s.recordFailure(worker.Name, status, err, kind)
		if time.Since(startedAt) > s.cfg.StabilityWindow {
			backoff = s.cfg.Backoff
		}
		select {
		case <-ctx.Done():
			s.finish(status)
			return
		case <-time.After(backoff):
		}
		if backoff < s.cfg.MaxBackoff {
			backoff *= 2
			if backoff > s.cfg.MaxBackoff {
				backoff = s.cfg.MaxBackoff
			}
		}
	}
}

// markStable promotes a worker to healthy only if the attempt it was
// scheduled for is still running.
func (s *Supervisor) markStable(name string, attempt uint64) {
	s.mu.Lock()
	status, ok := s.statuses[name]
	if !ok || !status.Running || status.attempt != attempt {
		s.mu.Unlock()
		return
	}
	status.Healthy = true
	allHealthy := true
	for _, other := range s.statuses {
		if !other.Healthy {
			allHealthy = false
			break
		}
	}
	s.mu.Unlock()
	if allHealthy {
		s.cfg.State.SetWorkersHealthy(true)
	}
}

// finish records a worker stop due to cancellation.
func (s *Supervisor) finish(status *WorkerStatus) {
	s.mu.Lock()
	status.Running = false
	status.Healthy = false
	status.LastExit = "STOPPED"
	s.mu.Unlock()
	s.cfg.State.SetWorkersHealthy(false)
}

// safeRunWorker runs a worker and reports a panic separately from an error.
func safeRunWorker(ctx context.Context, fn func(context.Context) error) (err error, panicked bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
			panicked = true
		}
	}()
	return fn(ctx), false
}

// recordFailure marks readiness unhealthy; recovery only happens after a
// stable run.
func (s *Supervisor) recordFailure(name string, status *WorkerStatus, err error, kind string) {
	s.mu.Lock()
	status.Restarts++
	status.LastError = err.Error()
	status.Running = false
	status.Healthy = false
	status.LastExit = kind
	s.mu.Unlock()

	s.cfg.State.SetWorkersHealthy(false)
	s.cfg.Logger.Warn("background worker failed; restarting",
		slog.String("worker", name), slog.String("error", err.Error()), slog.String("kind", kind))
}

// Stop cancels the workers and waits for them to return.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("bootstrap: workers did not stop: %w", ctx.Err())
	}
}

// Snapshot returns the worker statuses, sorted by name.
func (s *Supervisor) Snapshot() []WorkerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]WorkerStatus, 0, len(s.statuses))
	for _, status := range s.statuses {
		out = append(out, *status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
