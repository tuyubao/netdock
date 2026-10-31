package traffic

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"

	"netdock/internal/core"
)

// Collector runs one traffic sample: it observes the core process identity,
// reconciles the epoch, reads the StatsService counters and applies them to
// the ledger. It never resets counters, never takes the mutation lease, and
// never fabricates traffic for unobservable intervals.
type Collector struct {
	db       *sql.DB
	repo     *Repository
	epochs   *EpochManager
	counters core.TrafficCounterReader
	probe    ProcessIdentityProbe
	logger   *slog.Logger

	// mu guards lastSampleFailed. Concurrent samples of the same node are
	// legal (the ledger serializes them), so the carried flag needs its
	// own synchronization.
	mu sync.Mutex
	// lastSampleFailed is carried to the next Observe call: when the API
	// was unreachable at the previous sample and the identity then changes,
	// the epoch anomaly becomes API_UNAVAILABLE.
	lastSampleFailed bool
}

// CollectorConfig configures a Collector.
type CollectorConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Repo is the traffic repository.
	Repo *Repository
	// Epochs is the epoch manager.
	Epochs *EpochManager
	// Counters reads the StatsService counters.
	Counters core.TrafficCounterReader
	// Probe observes the core process identity.
	Probe ProcessIdentityProbe
	// Logger receives sampling events.
	Logger *slog.Logger
}

// NewCollector returns a collector.
func NewCollector(cfg CollectorConfig) (*Collector, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewCollector", "database is required")
	}
	if cfg.Repo == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewCollector", "repository is required")
	}
	if cfg.Epochs == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewCollector", "epoch manager is required")
	}
	if cfg.Counters == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewCollector", "counter reader is required")
	}
	if cfg.Probe == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewCollector", "process identity probe is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Collector{
		db: cfg.DB, repo: cfg.Repo, epochs: cfg.Epochs, counters: cfg.Counters,
		probe: cfg.Probe, logger: logger,
	}, nil
}

// Sample takes one traffic sample of a node.
func (c *Collector) Sample(ctx context.Context, nodeID string) error {
	const op = "traffic.Collector.Sample"

	identity, err := c.probe.Probe(ctx)
	if err != nil {
		// Without an identity there is no continuity proof and no epoch
		// to attribute anything to: nothing is written.
		c.logger.Warn("traffic sample aborted: process identity unavailable",
			slog.String("node_id", nodeID), slog.String("error_class", errorClassName(err)))
		return core.NewErrorf(core.ErrUnavailable, op, "observe process identity: %v", err)
	}

	epoch, err := c.epochs.Observe(ctx, nodeID, identity, false, c.lastSampleFailedValue())
	if err != nil {
		return err
	}

	snapshot, err := c.counters.ReadUserCounters(ctx)
	if err != nil {
		c.setLastSampleFailed(true)
		// The interval since the last successful sample is unobservable:
		// record the gap, do not touch the ledger or the timestamp.
		since := epoch.OpenedAtMs
		if epoch.LastSampledAtMs != nil {
			since = *epoch.LastSampledAtMs
		}
		if gapErr := c.repo.RecordGap(ctx, nodeID, epoch.ID, gapReasonAPIUnavailable,
			nil, since, nil, `{"note":"the core API was unreachable for this sample"}`); gapErr != nil {
			c.logger.Warn("traffic gap recording failed", slog.String("node_id", nodeID), slog.String("error_class", errorClassName(gapErr)))
		}
		c.logger.Warn("traffic sample failed",
			slog.String("node_id", nodeID), slog.String("error_class", errorClassName(err)))
		return core.NewErrorf(core.ErrUnavailable, op, "read user counters: %v", err)
	}
	c.setLastSampleFailed(false)

	// The counters were read over an interval during which the core may
	// have restarted. A second identity observation proves the sample is
	// still from the same process; otherwise the counters are discarded and
	// the window becomes a gap.
	after, probeErr := c.probe.Probe(ctx)
	if probeErr != nil || !sameCoreIdentity(identity, after) {
		since := epoch.OpenedAtMs
		if epoch.LastSampledAtMs != nil {
			since = *epoch.LastSampledAtMs
		}
		detail := `{"note":"the core identity was not stable while the sample was read"}`
		if probeErr != nil {
			detail = `{"note":"the core identity could not be re-observed after the sample"}`
		}
		if err := c.repo.RecordGap(ctx, nodeID, epoch.ID, gapReasonCollectorPaused,
			nil, since, nil, detail); err != nil {
			c.logger.Warn("traffic gap recording failed", slog.String("node_id", nodeID), slog.String("error_class", errorClassName(err)))
		}
		return core.NewErrorf(core.ErrAbnormalResponse, "traffic.Collector.Sample",
			"the core identity changed while the sample was read; the sample was discarded")
	}

	if _, err := c.repo.ApplySample(ctx, nodeID, epoch, snapshot.Counters); err != nil {
		c.logger.Warn("traffic sample application failed",
			slog.String("node_id", nodeID), slog.String("error_class", errorClassName(err)))
		return err
	}
	return nil
}

func (c *Collector) lastSampleFailedValue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSampleFailed
}

func (c *Collector) setLastSampleFailed(value bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastSampleFailed = value
}

// sameCoreIdentity reports whether two identity observations describe the
// same process. Raw ticks and boot id win; a legacy identity without them
// falls back to the PID and wall-clock start time.
func sameCoreIdentity(first, second core.CoreProcessIdentity) bool {
	if first.PID != second.PID {
		return false
	}
	if first.StartTicks > 0 && second.StartTicks > 0 {
		if first.StartTicks != second.StartTicks {
			return false
		}
		if first.BootID != "" && second.BootID != "" && first.BootID != second.BootID {
			return false
		}
		return true
	}
	return first.StartedAt.Equal(second.StartedAt)
}

func errorClassName(err error) string {
	switch {
	case errors.Is(err, core.ErrDeadlineExceeded):
		return "DEADLINE_EXCEEDED"
	case errors.Is(err, core.ErrUnavailable):
		return "UNAVAILABLE"
	}
	if class := core.ClassOf(err); class != nil {
		return class.Error()
	}
	return "UNKNOWN"
}
