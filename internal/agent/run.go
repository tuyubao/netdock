package agent

import (
	"context"
	"fmt"
	"strings"
)

// Run starts the Agent process with the real fixed local executor.
func Run(ctx context.Context, cfg Config) error {
	if strings.TrimSpace(cfg.XrayBinaryPath) == "" {
		return fmt.Errorf("agent: xray_binary_path is required")
	}
	store, err := OpenStore(cfg.DataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	executor, sampler, err := NewProductionExecutor(store, cfg.DataDir, cfg.TLSDir, cfg.XrayBinaryPath, cfg.NodeID)
	if err != nil {
		return err
	}
	runner, err := NewRunner(RunnerConfig{Config: cfg, Store: store, Executor: executor, Traffic: sampler})
	if err != nil {
		return err
	}
	return runner.Run(ctx)
}
