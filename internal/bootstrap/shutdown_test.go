package bootstrap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func shutdownLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunShutdownSamplesOnlyAfterWorkersStop(t *testing.T) {
	var order []string
	var mu sync.Mutex
	record := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}
	runShutdown(context.Background(), shutdownHooks{
		StopHTTP: func(context.Context) error { record("http"); return nil },
		StopWorkers: func(context.Context) error {
			time.Sleep(10 * time.Millisecond)
			record("workers")
			return nil
		},
		FinalSample:  func(context.Context) error { record("sample"); return nil },
		CloseOrderly: func(context.Context) error { record("orderly"); return nil },
		CloseAdapter: func() { record("adapter") },
		CloseDB:      func() { record("db") },
	}, shutdownLogger())
	got := strings.Join(order, ",")
	want := "http,workers,sample,orderly,adapter,db"
	if got != want {
		t.Fatalf("shutdown order = %s, want %s", got, want)
	}
}

func TestRunShutdownSkipsTheSampleWhenWorkersDoNotStop(t *testing.T) {
	sampled := false
	closed := false
	runShutdown(context.Background(), shutdownHooks{
		StopWorkers: func(context.Context) error { return errors.New("workers stuck") },
		FinalSample: func(context.Context) error { sampled = true; return nil },
		CloseDB:     func() { closed = true },
	}, shutdownLogger())
	if sampled {
		t.Fatal("the final sample ran while workers were still alive")
	}
	if !closed {
		t.Fatal("the database was not closed")
	}
}

func TestRunShutdownKeepsGapSemanticsWhenTheSampleFails(t *testing.T) {
	closedOrderly := false
	runShutdown(context.Background(), shutdownHooks{
		FinalSample:  func(context.Context) error { return errors.New("stale identity") },
		CloseOrderly: func(context.Context) error { closedOrderly = true; return nil },
	}, shutdownLogger())
	if closedOrderly {
		t.Fatal("the epoch was marked COMPLETE after a failed sample")
	}
}

func TestRunShutdownSamplesOnAnIndependentBoundedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var sampleErr error
	sampled := make(chan struct{})
	start := time.Now()
	runShutdown(ctx, shutdownHooks{
		StopHTTP:    func(context.Context) error { return nil },
		StopWorkers: func(context.Context) error { return nil },
		FinalSample: func(sampleCtx context.Context) error {
			close(sampled)
			<-sampleCtx.Done() // block until the sample timeout fires
			sampleErr = sampleCtx.Err()
			return sampleErr
		},
		SampleTimeout: 30 * time.Millisecond,
	}, shutdownLogger())
	<-sampled
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("shutdown took %s, want a bounded sample", elapsed)
	}
	if !errors.Is(sampleErr, context.DeadlineExceeded) {
		t.Fatalf("sample context error = %v, want the independent bounded deadline", sampleErr)
	}
}
