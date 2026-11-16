package configapply

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"github.com/oklog/ulid/v2"

	"netdock/internal/config"
	"netdock/internal/core"
)

type Effective interface {
	Preview(context.Context, config.ApplyInput) (*config.PreparedDocument, error)
	Accept(context.Context, config.ApplyInput, *config.PreparedDocument) error
	MarkApplied(context.Context, string, string) error
}

type Validator interface {
	Validate(context.Context, string, []byte, []string) error
}
type RuntimeWriter interface {
	Write(context.Context, string, []byte) error
}
type HealthChecker interface {
	Check(context.Context, string, []byte) error
}

type ServiceConfig struct {
	DB         *sql.DB
	Effective  Effective
	Validator  Validator
	Writer     RuntimeWriter
	Controller core.ProcessController
	Health     HealthChecker
}

type pendingApply struct {
	request  config.ApplyInput
	prepared *config.PreparedDocument
}

type Service struct {
	db         *sql.DB
	effective  Effective
	validator  Validator
	writer     RuntimeWriter
	controller core.ProcessController
	health     HealthChecker
	mu         sync.Mutex
	pending    map[string]pendingApply
}

func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.DB == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "database is required")
	case cfg.Effective == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "effective service is required")
	case cfg.Validator == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "validator is required")
	case cfg.Writer == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "runtime writer is required")
	case cfg.Controller == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "process controller is required")
	case cfg.Health == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewService", "health checker is required")
	}
	return &Service{db: cfg.DB, effective: cfg.Effective, validator: cfg.Validator, writer: cfg.Writer, controller: cfg.Controller, health: cfg.Health, pending: map[string]pendingApply{}}, nil
}

func (s *Service) Apply(ctx context.Context, req Request) (*Operation, error) {
	if strings.TrimSpace(req.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.Service.Apply", "node id is required")
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM config_apply_operations WHERE node_id=? AND state NOT IN ('SUCCEEDED','FAILED')`, req.NodeID).Scan(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, ErrApplyInProgress
	}
	input := config.ApplyInput{NodeID: req.NodeID, Editable: req.Editable, ExpectedDesiredSHA256: req.ExpectedDesiredSHA256, ExpectedAppliedSHA256: req.ExpectedAppliedSHA256, AdminID: req.ActorID}
	prepared, err := s.effective.Preview(ctx, input)
	if err != nil {
		return nil, err
	}
	stamp := now().UnixMilli()
	op := &Operation{ID: ulid.Make().String(), NodeID: req.NodeID, State: StateValidating, Source: req.Source, CandidateSHA256: prepared.SHA256, Generation: prepared.Generation, CreatedAtMs: stamp, UpdatedAtMs: stamp}
	_, err = s.db.ExecContext(ctx, `INSERT INTO config_apply_operations(id,node_id,state,source,candidate_sha256,generation,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,?,?)`, op.ID, op.NodeID, string(op.State), op.Source, op.CandidateSHA256, op.Generation, stamp, stamp)
	if err != nil {
		if strings.Contains(err.Error(), "idx_config_apply_one_active") {
			return nil, ErrApplyInProgress
		}
		return nil, err
	}
	s.mu.Lock()
	s.pending[op.ID] = pendingApply{request: input, prepared: prepared}
	s.mu.Unlock()
	return op, nil
}

func (s *Service) Run(ctx context.Context, id string) error {
	s.mu.Lock()
	pending, ok := s.pending[id]
	s.mu.Unlock()
	if !ok {
		return core.NewError(core.ErrNotFound, "configapply.Service.Run", "pending apply not found")
	}
	fail := func(code string, err error) error { s.fail(ctx, id, code); return err }
	if err := s.validator.Validate(ctx, pending.request.NodeID, pending.prepared.Effective, pending.prepared.Secrets); err != nil {
		return fail("VALIDATION_FAILED", err)
	}
	if err := s.transition(ctx, id, StatePlanning); err != nil {
		return err
	}
	if err := s.effective.Accept(ctx, pending.request, pending.prepared); err != nil {
		return fail("ACCEPT_FAILED", err)
	}
	if err := s.transition(ctx, id, StateWritingConfig); err != nil {
		return err
	}
	if err := s.writer.Write(ctx, pending.request.NodeID, pending.prepared.Effective); err != nil {
		return fail("WRITE_FAILED", err)
	}
	if err := s.transition(ctx, id, StateRestarting); err != nil {
		return err
	}
	if err := s.controller.Restart(ctx); err != nil {
		return fail("RESTART_FAILED", err)
	}
	if err := s.transition(ctx, id, StateHealthChecking); err != nil {
		return err
	}
	if err := s.health.Check(ctx, pending.request.NodeID, pending.prepared.Effective); err != nil {
		return fail("HEALTH_FAILED", err)
	}
	if err := s.transition(ctx, id, StateVerifying); err != nil {
		return err
	}
	if err := s.effective.MarkApplied(ctx, pending.request.NodeID, pending.prepared.SHA256); err != nil {
		return fail("VERIFY_FAILED", err)
	}
	if err := s.finish(ctx, id, StateSucceeded, "", ""); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
	return nil
}

func (s *Service) Get(ctx context.Context, id string) (*Operation, error) {
	var op Operation
	var finished sql.NullInt64
	var code sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id,node_id,state,source,desired_sha256,applied_sha256,candidate_sha256,generation,error_code,error_message,created_at_ms,updated_at_ms,finished_at_ms FROM config_apply_operations WHERE id=?`, id).Scan(&op.ID, &op.NodeID, &op.State, &op.Source, &op.DesiredSHA256, &op.AppliedSHA256, &op.CandidateSHA256, &op.Generation, &code, &op.ErrorMessage, &op.CreatedAtMs, &op.UpdatedAtMs, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewError(core.ErrNotFound, "configapply.Service.Get", "apply operation not found")
	}
	if err != nil {
		return nil, err
	}
	if code.Valid {
		op.ErrorCode = code.String
	}
	if finished.Valid {
		v := finished.Int64
		op.FinishedAtMs = &v
	}
	return &op, nil
}

func (s *Service) transition(ctx context.Context, id string, state State) error {
	_, err := s.db.ExecContext(ctx, `UPDATE config_apply_operations SET state=?,updated_at_ms=? WHERE id=? AND state NOT IN ('SUCCEEDED','FAILED')`, string(state), now().UnixMilli(), id)
	return err
}
func (s *Service) finish(ctx context.Context, id string, state State, code, message string) error {
	stamp := now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `UPDATE config_apply_operations SET state=?,error_code=NULLIF(?,''),error_message=?,updated_at_ms=?,finished_at_ms=? WHERE id=?`, string(state), code, message, stamp, stamp, id)
	return err
}
func (s *Service) fail(ctx context.Context, id, code string) {
	_ = s.finish(ctx, id, StateFailed, code, "the configuration apply failed during "+strings.ToLower(strings.TrimSuffix(code, "_FAILED")))
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}
