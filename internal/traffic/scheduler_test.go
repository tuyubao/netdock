package traffic

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSampler struct {
	calls int32
	err   error
	block chan struct{}
}

func (s *fakeSampler) Sample(context.Context, string) error {
	atomic.AddInt32(&s.calls, 1)
	if s.block != nil {
		<-s.block
	}
	return s.err
}

func TestSchedulerRunsOnce(t *testing.T) {
	sampler := &fakeSampler{}
	scheduler, err := NewScheduler(SchedulerConfig{
		Sampler: sampler, NodeID: "node-1", Interval: time.Hour, Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	if err := scheduler.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if atomic.LoadInt32(&sampler.calls) != 1 {
		t.Fatalf("calls = %d, want 1", sampler.calls)
	}
}

// A failed sample never stops the loop: the gap handling belongs to the
// collector, and the next interval must still run.
func TestSchedulerContinuesAfterFailures(t *testing.T) {
	sampler := &fakeSampler{err: errors.New("api down")}
	scheduler, err := NewScheduler(SchedulerConfig{
		Sampler: sampler, NodeID: "node-1", Interval: 10 * time.Millisecond, Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := scheduler.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if atomic.LoadInt32(&sampler.calls) < 2 {
		t.Fatalf("calls = %d, want the loop to keep sampling despite failures", sampler.calls)
	}
}

func TestSchedulerStopsOnCancellation(t *testing.T) {
	sampler := &fakeSampler{}
	scheduler, err := NewScheduler(SchedulerConfig{
		Sampler: sampler, NodeID: "node-1", Interval: 10 * time.Millisecond, Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v after cancellation, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func TestNewSchedulerRejectsInvalidConfig(t *testing.T) {
	if _, err := NewScheduler(SchedulerConfig{NodeID: "node-1", Interval: time.Second}); err == nil {
		t.Fatal("NewScheduler accepted a nil sampler")
	}
	if _, err := NewScheduler(SchedulerConfig{Sampler: &fakeSampler{}, Interval: time.Second}); err == nil {
		t.Fatal("NewScheduler accepted an empty node id")
	}
	if _, err := NewScheduler(SchedulerConfig{Sampler: &fakeSampler{}, NodeID: "node-1"}); err == nil {
		t.Fatal("NewScheduler accepted a zero interval")
	}
}
