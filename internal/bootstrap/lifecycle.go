package bootstrap

import (
	"context"
	"os/signal"
	"syscall"
	"time"
)

// shutdownTimeout bounds graceful shutdown after termination.
const shutdownTimeout = 10 * time.Second

// Run blocks until ctx is cancelled or SIGTERM/SIGINT arrives, then shuts the
// process down gracefully within shutdownTimeout. It returns nil for a clean
// shutdown.
func (a *App) Run(ctx context.Context) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	<-ctx.Done()
	// Restore default signal behavior so a repeated signal terminates hard.
	stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return a.shutdown(shutdownCtx)
}

// shutdown stops components in the reverse order of startup. Task 1 has no
// components yet; the architecture shutdown sequence (stop accepting
// mutations, drain operations and leases, final traffic sample, close gRPC
// and SQLite) lands in later tasks.
func (a *App) shutdown(ctx context.Context) error {
	_ = ctx // no components to stop in Task 1
	return nil
}
