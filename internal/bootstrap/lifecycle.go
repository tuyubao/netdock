package bootstrap

import (
	"context"
	"log/slog"
	"os/signal"
	"syscall"
	"time"
)

// shutdownTimeout bounds graceful shutdown after termination.
const shutdownTimeout = 10 * time.Second

// signalContext derives the process context and installs SIGTERM/SIGINT
// handling. The returned stop restores the default behavior so a repeated
// signal terminates hard.
func signalContext(ctx context.Context) (context.Context, func()) {
	return signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
}

// finalSampleTimeout bounds the shutdown traffic sample. The sample runs on
// its own background context: the shutdown context may already be cancelled.
const finalSampleTimeout = 3 * time.Second

// shutdownHooks is the testable shutdown sequence. Nil hooks are skipped.
type shutdownHooks struct {
	StopHTTP      func(ctx context.Context) error
	StopAgentHTTP func(ctx context.Context) error
	StopWorkers   func(ctx context.Context) error
	FinalSample   func(ctx context.Context) error
	CloseOrderly  func(ctx context.Context) error
	CloseAdapter  func()
	CloseDB       func()
	SampleTimeout time.Duration
}

// runShutdown stops HTTP, stops the workers, then (only if the workers
// stopped cleanly) attempts one final traffic sample on an independent,
// bounded context. The epoch is marked COMPLETE only when the sample
// succeeded; failures, timeouts and identity changes leave the
// INCOMPLETE/gap semantics intact. gRPC and SQLite close after the sample.
func runShutdown(ctx context.Context, hooks shutdownHooks, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if hooks.StopHTTP != nil {
		if err := hooks.StopHTTP(ctx); err != nil {
			logger.Warn("HTTP shutdown incomplete", slog.String("error", err.Error()))
		}
	}
	workersStopped := true
	if hooks.StopAgentHTTP != nil {
		if err := hooks.StopAgentHTTP(ctx); err != nil {
			logger.Warn("Agent HTTP shutdown failed", slog.String("error", err.Error()))
		}
	}
	if hooks.StopWorkers != nil {
		if err := hooks.StopWorkers(ctx); err != nil {
			workersStopped = false
			logger.Warn("worker shutdown incomplete; skipping the final sample", slog.String("error", err.Error()))
		}
	}
	if workersStopped && hooks.FinalSample != nil {
		timeout := hooks.SampleTimeout
		if timeout <= 0 {
			timeout = finalSampleTimeout
		}
		sampleCtx, cancel := context.WithTimeout(context.Background(), timeout)
		err := hooks.FinalSample(sampleCtx)
		cancel()
		if err != nil {
			logger.Warn("final traffic sample failed; epoch integrity is preserved", slog.String("error", err.Error()))
		} else if hooks.CloseOrderly != nil {
			if err := hooks.CloseOrderly(context.Background()); err != nil {
				logger.Warn("orderly epoch close failed", slog.String("error", err.Error()))
			}
		}
	}
	if hooks.CloseAdapter != nil {
		hooks.CloseAdapter()
	}
	if hooks.CloseDB != nil {
		hooks.CloseDB()
	}
}
