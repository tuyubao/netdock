package agent

import (
	"context"
	"fmt"
	"netdock/internal/process"
	"os"
	"path/filepath"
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
	var executor *LocalExecutor
	var sampler *TrafficSampler
	if os.Getenv("NETDOCK_MANAGE_CHILD") == "1" {
		child := process.NewChild(cfg.XrayBinaryPath, filepath.Join(cfg.DataDir, "config", "active.json"))
		defer child.Close()
		if err := child.Restart(ctx); err != nil && !os.IsNotExist(err) {
			return err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go child.Supervise(ctx)
		executor, sampler, err = newExecutor(store, cfg.DataDir, cfg.TLSDir, cfg.XrayBinaryPath, cfg.NodeID, child, child)
	} else {
		executor, sampler, err = NewProductionExecutor(store, cfg.DataDir, cfg.TLSDir, cfg.XrayBinaryPath, cfg.NodeID)
	}
	if err != nil {
		return err
	}
	runner, err := NewRunner(RunnerConfig{Config: cfg, Store: store, Executor: executor, Traffic: sampler})
	if err != nil {
		return err
	}
	return runner.Run(ctx)
}
