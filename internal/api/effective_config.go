package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"netdock/internal/config"
	"netdock/internal/configapply"
)

type EffectiveConfigReader interface {
	Get(context.Context, string) (*config.EffectiveDocument, error)
}

type ConfigApplyService interface {
	Apply(context.Context, configapply.Request) (*configapply.Operation, error)
	Get(context.Context, string) (*configapply.Operation, error)
	Run(context.Context, string) error
}

type effectiveConfigDTO struct {
	Content         json.RawMessage         `json:"content"`
	EditableContent json.RawMessage         `json:"editable_content"`
	DesiredSHA256   string                  `json:"desired_sha256"`
	AppliedSHA256   string                  `json:"applied_sha256"`
	Protected       []config.ProtectedRange `json:"protected"`
}

func (s *server) getEffectiveConfig(c *gin.Context) {
	if s.cfg.EffectiveConfig == nil {
		writeError(c, http.StatusServiceUnavailable, "CONFIG_APPLY_UNAVAILABLE", "effective configuration is unavailable")
		return
	}
	doc, err := s.cfg.EffectiveConfig.Get(c.Request.Context(), c.Param("node_id"))
	if err != nil {
		mapError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.JSON(http.StatusOK, effectiveConfigDTO{
		Content: doc.Content, EditableContent: doc.EditableContent,
		DesiredSHA256: doc.DesiredSHA256, AppliedSHA256: doc.AppliedSHA256,
		Protected: doc.Protected,
	})
}

type effectiveApplyRequest struct {
	Editable              json.RawMessage `json:"editable"`
	ExpectedDesiredSHA256 string          `json:"expected_desired_sha256"`
	ExpectedAppliedSHA256 string          `json:"expected_applied_sha256"`
}

func (s *server) applyEffectiveConfig(c *gin.Context) {
	if s.cfg.ConfigApplies == nil {
		writeError(c, http.StatusServiceUnavailable, "CONFIG_APPLY_UNAVAILABLE", "configuration apply is unavailable")
		return
	}
	var req effectiveApplyRequest
	if err := decodeJSON(c, &req); err != nil || len(req.Editable) == 0 {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "editable configuration is required")
		return
	}
	op, err := s.cfg.ConfigApplies.Apply(c.Request.Context(), configapply.Request{
		NodeID: c.Param("node_id"), Editable: req.Editable,
		ExpectedDesiredSHA256: req.ExpectedDesiredSHA256,
		ExpectedAppliedSHA256: req.ExpectedAppliedSHA256,
		ActorID:               adminID(c), Source: "FULL_CONFIG",
	})
	if err != nil {
		switch {
		case errors.Is(err, config.ErrEffectiveConflict), errors.Is(err, configapply.ErrApplyInProgress):
			writeError(c, http.StatusConflict, "CONFIG_CONFLICT", "the configuration changed or another apply is running")
		default:
			mapError(c, err)
		}
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusAccepted, toConfigApplyDTO(op))
	go func(id string) { _ = s.cfg.ConfigApplies.Run(context.Background(), id) }(op.ID)
}

func (s *server) getConfigApply(c *gin.Context) {
	if s.cfg.ConfigApplies == nil {
		writeError(c, http.StatusServiceUnavailable, "CONFIG_APPLY_UNAVAILABLE", "configuration apply is unavailable")
		return
	}
	op, err := s.cfg.ConfigApplies.Get(c.Request.Context(), c.Param("operation_id"))
	if err != nil {
		mapError(c, err)
		return
	}
	if op.NodeID != c.Param("node_id") {
		writeError(c, http.StatusNotFound, "NOT_FOUND", "the apply operation does not belong to this node")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, toConfigApplyDTO(op))
}

type configApplyDTO struct {
	ID              string `json:"id"`
	NodeID          string `json:"node_id"`
	State           string `json:"state"`
	Source          string `json:"source,omitempty"`
	CandidateSHA256 string `json:"candidate_sha256,omitempty"`
	Generation      int64  `json:"generation"`
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAtMs     int64  `json:"created_at_ms"`
	UpdatedAtMs     int64  `json:"updated_at_ms"`
	FinishedAtMs    *int64 `json:"finished_at_ms,omitempty"`
}

func toConfigApplyDTO(op *configapply.Operation) configApplyDTO {
	return configApplyDTO{ID: op.ID, NodeID: op.NodeID, State: string(op.State), Source: op.Source,
		CandidateSHA256: op.CandidateSHA256, Generation: op.Generation, ErrorCode: op.ErrorCode,
		ErrorMessage: op.ErrorMessage, CreatedAtMs: op.CreatedAtMs, UpdatedAtMs: op.UpdatedAtMs, FinishedAtMs: op.FinishedAtMs}
}
