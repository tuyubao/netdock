package traffic

import (
	"context"
	"database/sql"
	"log/slog"

	"netdock/internal/core"
	"netdock/internal/database"
)

// EpochManager owns the epoch lifecycle: it compares the observed core
// process identity with the open epoch and opens, closes and replaces
// epochs exactly as ARCHITECTURE_DESIGN.md section 7.2 step 2 requires.
//
// Identity is the wall-clock-independent triple (PID, BootID, StartTicks).
// A system clock adjustment therefore never looks like a restart; an epoch
// written before migration 0003 has no ticks and falls back to the legacy
// pid + wall-clock start comparison.
//
// The rules:
//
//   - no open epoch: open DISCOVERED (known identity) or UNKNOWN (no
//     identity yet); when a closed epoch of the same identity exists, the
//     cursors are carried over as CONTINUOUS — the counters kept counting
//     while NetDock was down, and the chain must not lose or double count;
//   - open epoch without identity (created by SeedKnownZeroUser): fill the
//     first observed identity, keep the epoch;
//   - same identity: keep the epoch;
//   - changed identity: close the old epoch COMPLETE after an orderly final
//     sample, otherwise INCOMPLETE (UNGRACEFUL_EXIT, or API_UNAVAILABLE
//     when the last sample attempt failed) with the gap beginning at the
//     persisted last sample — never the poll interval;
//   - ambiguous identity: no continuity proof exists; close the old epoch
//     INCOMPLETE/IDENTITY_AMBIGUOUS and open an UNKNOWN one.
type EpochManager struct {
	repo   *Repository
	logger *slog.Logger
}

// NewEpochManager returns an epoch manager.
func NewEpochManager(repo *Repository, logger *slog.Logger) (*EpochManager, error) {
	if repo == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "traffic.NewEpochManager", "repository is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &EpochManager{repo: repo, logger: logger}, nil
}

// Observe reconciles the open epoch with the observed process identity and
// returns the epoch the next sample belongs to.
//
// orderlyPrevious reports that the last sample of the previous process was
// a controlled pre-stop final sample. lastSampleFailed reports that the
// last sample attempt could not reach the core API.
func (m *EpochManager) Observe(ctx context.Context, nodeID string, identity core.CoreProcessIdentity, orderlyPrevious, lastSampleFailed bool) (*Epoch, error) {
	const op = "traffic.EpochManager.Observe"
	// A trustworthy identity needs both the PID and a stable start marker:
	// either the raw start ticks (or boot id) of the new reader, or the
	// legacy wall-clock start time. Anything less cannot prove continuity
	// or a restart, so it must never authorize a zero baseline.
	known := identity.PID > 0 && (identity.StartTicks > 0 || identity.BootID != "" || !identity.StartedAt.IsZero())

	var epoch *Epoch
	err := database.WithImmediateTx(ctx, m.repo.db, func(tx *sql.Tx) error {
		open, err := m.repo.findOpenEpochTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		switch {
		case open == nil && !known:
			epoch, err = m.repo.insertEpochTx(ctx, tx, nodeID, epochReasonUnknown, nil, nil, nil, nil, nil)
			return err
		case open == nil:
			// A closed epoch of the same process (NetDock restarted, the core
			// did not) must be reused: the identity triple is unique per node
			// and the counters continued, so the existing epoch and its
			// cursors stay authoritative.
			if previous, err := m.repo.findClosedEpochByIdentityTx(ctx, tx, nodeID,
				identity.PID, identity.BootID, identity.StartTicks, identity.StartedAt.UnixMilli()); err != nil {
				return err
			} else if previous != nil {
				if err := m.repo.reopenEpochTx(ctx, tx, previous); err != nil {
					return err
				}
				epoch = previous
				return nil
			}
			epoch, err = m.repo.insertEpochTx(ctx, tx, nodeID, epochReasonDiscovered,
				intPtr(identity.PID), bootIDPtr(identity.BootID), startTicksPtr(identity.StartTicks),
				int64Ptr(identity.StartedAt.UnixMilli()), uint32Ptr(identity.UptimeSeconds))
			if err != nil {
				return err
			}
			// The process changed while NetDock was down: the interval since
			// the last sample is unobservable and must be a gap.
			return m.repo.recordDowntimeGapTx(ctx, tx, nodeID, epoch)

		case open.PID == nil && !known:
			// Still no identity; keep the placeholder epoch.
			epoch = open
			return nil

		case open.PID == nil:
			// A counter-reset epoch has no provable process origin; it stays
			// identity-less, and continuity is carried by its cursors.
			if open.Reason == epochReasonCounterReset {
				epoch = open
				return nil
			}
			// First identity observation of a placeholder epoch. When the
			// identity already owns a closed epoch, it cannot be recorded
			// again (node/pid/start-time is unique); the cursors remain the
			// continuity source.
			exists, err := m.repo.epochIdentityExistsTx(ctx, tx, nodeID,
				identity.PID, identity.BootID, identity.StartTicks, identity.StartedAt.UnixMilli())
			if err != nil {
				return err
			}
			if exists {
				epoch = open
				return nil
			}
			if err := m.repo.fillEpochIdentityTx(ctx, tx, open, identity.PID,
				identity.BootID, identity.StartTicks, identity.StartedAt.UnixMilli(), identity.UptimeSeconds); err != nil {
				return err
			}
			epoch = open
			return nil

		case !known:
			// Ambiguous: continuity cannot be decided.
			if err := m.repo.closeEpochTx(ctx, tx, open, epochIntegrityIncomplete, anomalyIdentityAmbiguous); err != nil {
				return err
			}
			since := open.OpenedAtMs
			if open.IncompleteSinceMs != nil {
				since = *open.IncompleteSinceMs
			}
			if err := m.repo.recordGapTx(ctx, tx, nodeID, open.ID, gapReasonCollectorPaused,
				nil, since, nil, `{"note":"the core process identity could not be observed"}`); err != nil {
				return err
			}
			epoch, err = m.repo.insertEpochTx(ctx, tx, nodeID, epochReasonUnknown, nil, nil, nil, nil, nil)
			return err

		case legacyIdentityUpgrade(open, identity):
			// The open epoch predates migration 0003 and carries only a
			// wall-clock start time. Comparing it with a raw-ticks identity
			// would misread a clock adjustment as a restart and could count
			// counters from zero without evidence. Close it as ambiguous and
			// open an UNKNOWN epoch whose counters are baselined, not
			// zero-counted.
			if err := m.repo.closeEpochTx(ctx, tx, open, epochIntegrityIncomplete, anomalyIdentityAmbiguous); err != nil {
				return err
			}
			since := open.OpenedAtMs
			if open.IncompleteSinceMs != nil {
				since = *open.IncompleteSinceMs
			}
			if err := m.repo.recordGapTx(ctx, tx, nodeID, open.ID, gapReasonCollectorPaused,
				nil, since, nil, `{"note":"the historical epoch identity is not trustworthy"}`); err != nil {
				return err
			}
			epoch, err = m.repo.insertEpochTx(ctx, tx, nodeID, epochReasonUnknown, nil, nil, nil, nil, nil)
			return err

		case !sameIdentity(open, identity):
			// Identity change: the core restarted.
			if orderlyPrevious {
				if err := m.repo.closeEpochTx(ctx, tx, open, epochIntegrityComplete, ""); err != nil {
					return err
				}
			} else {
				anomaly := anomalyUngracefulExit
				if lastSampleFailed {
					anomaly = anomalyAPIUnavailable
				}
				if err := m.repo.closeEpochTx(ctx, tx, open, epochIntegrityIncomplete, anomaly); err != nil {
					return err
				}
				since := open.OpenedAtMs
				if open.IncompleteSinceMs != nil {
					since = *open.IncompleteSinceMs
				}
				gapReason := gapReasonUngracefulExit
				if lastSampleFailed {
					gapReason = gapReasonAPIUnavailable
				}
				if err := m.repo.recordGapTx(ctx, tx, nodeID, open.ID, gapReason,
					nil, since, nil, `{"note":"the core restarted without an orderly final sample"}`); err != nil {
					return err
				}
			}
			epoch, err = m.repo.insertEpochTx(ctx, tx, nodeID, epochReasonRestart,
				intPtr(identity.PID), bootIDPtr(identity.BootID), startTicksPtr(identity.StartTicks),
				int64Ptr(identity.StartedAt.UnixMilli()), uint32Ptr(identity.UptimeSeconds))
			return err

		default:
			epoch = open
			return nil
		}
	})
	if err != nil {
		return nil, err
	}
	return epoch, nil
}

// legacyIdentityUpgrade reports whether the open epoch has a wall-clock
// identity only (migration 0003 rows) while the observation carries the new
// raw-ticks identity. Continuity cannot be proven in that case.
func legacyIdentityUpgrade(open *Epoch, identity core.CoreProcessIdentity) bool {
	if open.PID == nil || open.StartTicks != nil || open.BootID != nil {
		return false
	}
	return identity.StartTicks > 0 || identity.BootID != ""
}

// sameIdentity decides whether the observed identity continues the open
// epoch. Raw start ticks plus the boot id win when both sides carry them;
// legacy rows fall back to pid and the wall-clock start time.
func sameIdentity(open *Epoch, identity core.CoreProcessIdentity) bool {
	if open.PID == nil || *open.PID != identity.PID {
		return false
	}
	if open.StartTicks != nil && identity.StartTicks > 0 {
		if *open.StartTicks != identity.StartTicks {
			return false
		}
		if open.BootID != nil && identity.BootID != "" && *open.BootID != identity.BootID {
			return false
		}
		return true
	}
	if open.ProcessStartedMs != nil && !identity.StartedAt.IsZero() {
		return *open.ProcessStartedMs == identity.StartedAt.UnixMilli()
	}
	// The open epoch recorded no start marker (legacy placeholder): a
	// same-PID observation is treated as continuous; a different process
	// would still be caught by the counter rollback rule.
	return true
}

func intPtr(value int) *int          { return &value }
func uint32Ptr(value uint32) *uint32 { return &value }

func bootIDPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func startTicksPtr(value uint64) *uint64 {
	if value == 0 {
		return nil
	}
	return &value
}

// CloseOrderly marks the open epoch COMPLETE after a successful final
// sample. It must only be called when the sample succeeded: a failed,
// timed-out, or stale sample leaves the epoch OPEN so the next observation
// records the appropriate INCOMPLETE anomaly and gap.
func (m *EpochManager) CloseOrderly(ctx context.Context, nodeID string) error {
	return database.WithImmediateTx(ctx, m.repo.db, func(tx *sql.Tx) error {
		open, err := m.repo.findOpenEpochTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if open == nil || open.LastSampledAtMs == nil {
			// No epoch or no successful sample: closing COMPLETE would claim
			// an observation that never happened.
			return nil
		}
		return m.repo.closeEpochTx(ctx, tx, open, epochIntegrityComplete, "")
	})
}
