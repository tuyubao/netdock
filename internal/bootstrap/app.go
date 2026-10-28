package bootstrap

import "fmt"

// App owns process composition and lifecycle. Task 1 wires no external
// components; later tasks attach the database, Xray gRPC client, background
// workers, and the Gin listener here, and extend shutdown in the
// architecture-defined order.
type App struct {
	cfg Config
}

// Config returns the validated immutable configuration the process runs with.
func (a *App) Config() Config { return a.cfg }

// NewApp validates cfg and constructs the application.
func NewApp(cfg Config) (*App, error) {
	if err := cfg.normalizeAndValidate(); err != nil {
		return nil, fmt.Errorf("bootstrap: invalid config: %w", err)
	}
	return &App{cfg: cfg}, nil
}
