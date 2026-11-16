package configapply

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/oklog/ulid/v2"

	"netdock/internal/config"
	"netdock/internal/core"
)

type RemoteDispatcher interface {
	DispatchEffective(context.Context, string, string, *config.PreparedDocument, string) error
}

type RemoteService struct {
	db         *sql.DB
	effective  Effective
	dispatcher RemoteDispatcher
}

func NewRemoteService(db *sql.DB, effective Effective, dispatcher RemoteDispatcher) (*RemoteService, error) {
	if db == nil || effective == nil || dispatcher == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "configapply.NewRemoteService", "database, effective service and dispatcher are required")
	}
	return &RemoteService{db: db, effective: effective, dispatcher: dispatcher}, nil
}

func (s *RemoteService) Apply(ctx context.Context, req Request) (*Operation, error) {
	input := config.ApplyInput{NodeID: req.NodeID, Editable: req.Editable, ExpectedDesiredSHA256: req.ExpectedDesiredSHA256, ExpectedAppliedSHA256: req.ExpectedAppliedSHA256, AdminID: req.ActorID}
	prepared, err := s.effective.Preview(ctx, input)
	if err != nil {
		return nil, err
	}
	if err := s.effective.Accept(ctx, input, prepared); err != nil {
		return nil, err
	}
	stamp := now().UnixMilli()
	op := &Operation{ID: ulid.Make().String(), NodeID: req.NodeID, State: StateValidating, Source: req.Source, CandidateSHA256: prepared.SHA256, Generation: prepared.Generation, CreatedAtMs: stamp, UpdatedAtMs: stamp}
	_, err = s.db.ExecContext(ctx, `INSERT INTO config_apply_operations(id,node_id,state,source,candidate_sha256,generation,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?,?,?,?)`, op.ID, op.NodeID, string(op.State), op.Source, op.CandidateSHA256, op.Generation, stamp, stamp)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrApplyInProgress
		}
		return nil, err
	}
	if err := s.dispatcher.DispatchEffective(ctx, req.NodeID, op.ID, prepared, req.ExpectedAppliedSHA256); err != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE config_apply_operations SET state='FAILED',error_code='DISPATCH_FAILED',error_message='the remote apply could not be dispatched',finished_at_ms=?,updated_at_ms=? WHERE id=?`, stamp, stamp, op.ID)
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE config_apply_operations SET state='WRITING_CONFIG',updated_at_ms=? WHERE id=?`, now().UnixMilli(), op.ID)
	if err == nil {
		op.State = StateWritingConfig
	}
	return op, err
}
func (s *RemoteService) Run(context.Context, string) error { return nil }
func (s *RemoteService) Get(ctx context.Context, id string) (*Operation, error) {
	var op Operation
	var finished sql.NullInt64
	var code sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id,node_id,state,source,desired_sha256,applied_sha256,candidate_sha256,generation,error_code,error_message,created_at_ms,updated_at_ms,finished_at_ms FROM config_apply_operations WHERE id=?`, id).Scan(&op.ID, &op.NodeID, &op.State, &op.Source, &op.DesiredSHA256, &op.AppliedSHA256, &op.CandidateSHA256, &op.Generation, &code, &op.ErrorMessage, &op.CreatedAtMs, &op.UpdatedAtMs, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewError(core.ErrNotFound, "configapply.RemoteService.Get", "operation not found")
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
