package traffic

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"netdock/internal/core"
)

// Sampler takes one traffic sample. The Collector implements it.
type Sampler interface {
	Sample(ctx context.Context, nodeID string) error
}

// Scheduler runs the periodic traffic collection of one node.
//
// Failures never stop the loop: the collector records the corresponding gap
// and the next interval samples again. Identity ambiguity and process
// restarts are decided by the epoch manager inside the collector, so the
// scheduler never interprets them itself.
type Scheduler struct {
	sampler  Sampler
	nodeID   string
	interval time.Duration
	logger   *slog.Logger
}

// SchedulerConfig configures a Scheduler.
type SchedulerConfig struct {
	// Sampler takes the samples.
	Sampler Sampler
	// NodeID is the node to sample.
	NodeID string
	// Interval is the sampling interval.
	Interval time.Duration
	// Logger receives sampling events without credential material.
	Logger *slog.Logger
}

// NewScheduler returns a scheduler.
func NewScheduler(cfg SchedulerConfig) (*Scheduler, error) {
	if cfg.Sampler == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewScheduler", "sampler is required")
	}
	if strings.TrimSpace(cfg.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewScheduler", "node id is required")
	}
	if cfg.Interval <= 0 {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewScheduler", "interval must be positive")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{sampler: cfg.Sampler, nodeID: cfg.NodeID, interval: cfg.Interval, logger: logger}, nil
}

// RunOnce takes one sample.
func (s *Scheduler) RunOnce(ctx context.Context) error {
	return s.sampler.Sample(ctx, s.nodeID)
}

// Run samples until the context is cancelled. It returns nil on a
// cancellation and only fails when the context ends for another reason.
func (s *Scheduler) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := s.RunOnce(ctx); err != nil {
				s.logger.Warn("traffic sample failed",
					slog.String("node_id", s.nodeID),
					slog.String("error_class", errorClassName(err)))
			}
		}
	}
}
