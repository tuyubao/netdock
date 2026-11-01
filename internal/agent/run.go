package agent

import (
	"context"
	"errors"
)

// Run starts the Agent process. The concrete local executor is wired by the
// Phase 4C composition; until then this method fails closed instead of
// pretending to manage a core.
func Run(ctx context.Context, cfg Config) error {
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	_ = ctx
	return errors.New("agent: local executor is not configured in this build")
}
