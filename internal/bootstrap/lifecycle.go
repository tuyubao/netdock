package bootstrap

import (
	"context"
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
