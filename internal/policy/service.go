package policy

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"

	"netdock/internal/audit"
	"netdock/internal/core"
	"netdock/internal/traffic"
)

// ServiceConfig wires the evaluator, the existing user suspension service and
// the audit sink.
type ServiceConfig struct {
	Repo      *Repository
	Cycles    *traffic.CycleService
	Suspender Suspender
	Audits    *audit.Repository
	Logger    *slog.Logger
}

// Service evaluates policies and executes at most one idempotent action per
// trigger.
type Service struct {
	repo      *Repository
	cycles    *traffic.CycleService
	suspender Suspender
	audits    *audit.Repository
	logger    *slog.Logger
}

// NewService returns a policy service.
func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.Repo == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "policy.NewService", "repository is required")
	case cfg.Cycles == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "policy.NewService", "usage cycle service is required")
	case cfg.Suspender == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "policy.NewService", "suspender is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{repo: cfg.Repo, cycles: cfg.Cycles, suspender: cfg.Suspender,
		audits: cfg.Audits, logger: logger}, nil
}

// Evaluate returns one user's truthful policy status.
func (s *Service) Evaluate(ctx context.Context, userID string) (*Status, error) {
	return s.repo.Evaluate(ctx, userID)
}

// List evaluates the bounded set of users with any configured policy.
func (s *Service) List(ctx context.Context) ([]Status, error) {
	ids, err := s.repo.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Status, 0, len(ids))
	for _, id := range ids {
		status, err := s.repo.Evaluate(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *status)
	}
	return out, nil
}

// UpdatePolicy patches a user policy.
func (s *Service) UpdatePolicy(ctx context.Context, userID string, update PolicyUpdate) (*Status, error) {
	return s.repo.UpdatePolicy(ctx, userID, update)
}

// Actions returns the bounded policy history of a user.
func (s *Service) Actions(ctx context.Context, userID string, limit int) ([]ActionRecord, error) {
	return s.repo.Actions(ctx, userID, limit)
}

// RunOnce evaluates every configured policy once. It is safe to run
// concurrently and across restarts: the unique trigger record is the
// idempotency boundary.
func (s *Service) RunOnce(ctx context.Context) (RunReport, error) {
	var report RunReport
	ids, err := s.repo.ListUsers(ctx)
	if err != nil {
		return report, err
	}
	for _, userID := range ids {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		status, err := s.repo.Evaluate(ctx, userID)
		if err != nil {
			return report, err
		}
		report.Evaluated++
		if status.QuotaAction != ActionNone && status.CycleID == "" {
			if err := s.cycles.EnsureOpen(ctx, userID); err != nil {
				s.logger.Warn("policy usage cycle unavailable", slog.String("user_id", userID))
				continue
			}
			status, err = s.repo.Evaluate(ctx, userID)
			if err != nil {
				return report, err
			}
		}
		if status.ExpiryAction == ActionSuspend && status.ExpiryState == ExpiryDue {
			key := "EXPIRY:" + strconv.FormatInt(*status.ExpiresAtMs, 10)
			suspended, skipped, failed := s.trigger(ctx, status, KindExpiry, key, "")
			switch {
			case suspended:
				report.Suspended++
			case skipped:
			case failed:
				report.Failed++
			}
		}
		if status.QuotaAction == ActionSuspend {
			key := "QUOTA:" + status.CycleID + ":" + limitKey(status.TrafficLimitBytes)
			switch status.QuotaState {
			case QuotaIndeterminate:
				details := statusDetails(status)
				inserted, err := s.repo.recordGapSkip(ctx, status.UserID, key, status.CycleID, details)
				if err != nil {
					return report, err
				}
				report.SkippedGap++
				if inserted {
					s.audit(ctx, "policy.quota.indeterminate", status.UserID, map[string]any{
						"user_id": status.UserID, "cycle_id": status.CycleID,
						"gaps": status.GapCount, "used_bytes": status.UsedBytes,
					})
				}
			case QuotaExceeded:
				suspended, skipped, failed := s.trigger(ctx, status, KindQuota, key, status.CycleID)
				switch {
				case suspended:
					report.Suspended++
				case skipped:
				case failed:
					report.Failed++
				}
			}
		}
	}
	return report, nil
}

func (s *Service) trigger(ctx context.Context, status *Status, kind, triggerKey, cycleID string) (suspended, skipped, failed bool) {
	details := statusDetails(status)
	action, proceed, err := s.repo.beginAction(ctx, status.UserID, kind, triggerKey, cycleID, details)
	if err != nil {
		s.logger.Warn("policy action claim failed", slog.String("user_id", status.UserID))
		return false, false, true
	}
	if !proceed {
		return false, true, false
	}
	if status.UserStatus != "ACTIVE" {
		_ = s.repo.finishAction(ctx, action.ID, StateSkippedInactive, "", details)
		return false, true, false
	}
	if err := s.suspender.Suspend(ctx, status.UserID); err != nil {
		_ = s.repo.finishAction(ctx, action.ID, StateRetryable, "SUSPEND_FAILED", details)
		s.audit(ctx, "policy."+lowerKind(kind)+".failed", status.UserID, map[string]any{
			"user_id": status.UserID, "trigger": triggerKey, "error_code": "SUSPEND_FAILED",
		})
		s.logger.Warn("policy suspension failed", slog.String("user_id", status.UserID),
			slog.String("policy", kind))
		return false, false, true
	}
	if err := s.repo.finishAction(ctx, action.ID, StateSucceeded, "", details); err != nil {
		// The suspension side effect happened; the action row will be
		// retried, but Suspend is idempotent at the user state machine.
		s.logger.Warn("policy action completion failed", slog.String("user_id", status.UserID))
	}
	s.audit(ctx, "policy."+lowerKind(kind)+".suspend", status.UserID, map[string]any{
		"user_id": status.UserID, "trigger": triggerKey, "cycle_id": cycleID,
		"used_bytes": status.UsedBytes, "limit_bytes": limitValue(status.TrafficLimitBytes),
	})
	return true, false, false
}

func (s *Service) audit(ctx context.Context, action, userID string, details map[string]any) {
	if s.audits == nil {
		return
	}
	event := audit.NewEvent(action, "user", audit.OutcomeSuccess)
	event.ActorType = audit.ActorSystem
	event.ResourceID = userID
	event.Details = details
	if err := s.audits.Append(ctx, event); err != nil {
		s.logger.Warn("policy audit append failed", slog.String("action", action))
	}
}

func statusDetails(status *Status) string {
	details, _ := json.Marshal(map[string]any{
		"used_bytes": status.UsedBytes, "limit_bytes": limitValue(status.TrafficLimitBytes),
		"cycle_id": status.CycleID, "cycle_starts_at_ms": status.CycleStartsAtMs,
		"integrity": status.Integrity, "gaps": status.GapCount,
	})
	return string(details)
}

func limitKey(limit *int64) string {
	if limit == nil {
		return "none"
	}
	return strconv.FormatInt(*limit, 10)
}

func limitValue(limit *int64) any {
	if limit == nil {
		return nil
	}
	return *limit
}

func lowerKind(kind string) string {
	if kind == KindExpiry {
		return "expiry"
	}
	return "quota"
}
