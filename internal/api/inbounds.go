package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/config"
	"netdock/internal/configapply"
	"netdock/internal/core"
	"netdock/internal/inbound"
)

// InboundMutations is the application service the inbound endpoints delegate
// to. The handlers never write SQL or touch the runtime directly.
type InboundMutations interface {
	Create(ctx context.Context, req inbound.CreateRequest) (*inbound.Inbound, error)
	Update(ctx context.Context, req inbound.UpdateRequest) (*inbound.Inbound, error)
	Delete(ctx context.Context, id string, expectedRevision int64) error
}

// InboundQueries is the read-only inbound surface.
type InboundQueries interface {
	List(ctx context.Context, nodeID string) ([]inbound.Inbound, error)
	Find(ctx context.Context, id string) (*inbound.Inbound, error)
	Generation(ctx context.Context, nodeID string) (int64, error)
}

// inboundTLSInput is the only accepted TLS input shape. It carries reference
// names, never a filesystem path.
type inboundTLSInput struct {
	ServerName     string   `json:"server_name"`
	CertificateRef string   `json:"certificate_ref"`
	KeyRef         string   `json:"key_ref"`
	ALPN           []string `json:"alpn"`
}

func (in inboundTLSInput) toTLSRef() inbound.TLSRef {
	return inbound.TLSRef{
		ServerName: in.ServerName, CertificateRef: in.CertificateRef,
		KeyRef: in.KeyRef, ALPN: in.ALPN,
	}
}

// inboundTLSView is the redacted TLS representation: references only.
type inboundTLSView struct {
	ServerName     string   `json:"server_name,omitempty"`
	CertificateRef string   `json:"certificate_ref,omitempty"`
	KeyRef         string   `json:"key_ref,omitempty"`
	ALPN           []string `json:"alpn,omitempty"`
}

// inboundDTO is the read-only inbound representation; it carries no TLS
// material or filesystem path.
type inboundDTO struct {
	ID                string         `json:"id"`
	NodeID            string         `json:"node_id"`
	Tag               string         `json:"tag"`
	Protocol          string         `json:"protocol"`
	Enabled           bool           `json:"enabled"`
	ListenAddress     string         `json:"listen_address"`
	ListenPort        uint32         `json:"listen_port"`
	AdvertisedPort    *uint32        `json:"advertised_port,omitempty"`
	Revision          int64          `json:"revision"`
	DesiredGeneration int64          `json:"desired_generation,omitempty"`
	TLS               inboundTLSView `json:"tls"`
	CreatedAtMs       int64          `json:"created_at_ms"`
	UpdatedAtMs       int64          `json:"updated_at_ms"`
}

func toInboundDTO(item inbound.Inbound) inboundDTO {
	return inboundDTO{
		ID: item.ID, NodeID: item.NodeID, Tag: item.Tag,
		Protocol: string(item.Protocol), Enabled: item.Enabled,
		ListenAddress: item.ListenAddress, ListenPort: item.Port,
		AdvertisedPort: item.AdvertisedPort,
		Revision:       item.Revision, DesiredGeneration: item.DesiredGeneration,
		TLS: inboundTLSView{
			ServerName: item.TLS.ServerName, CertificateRef: item.TLS.CertificateRef,
			KeyRef: item.TLS.KeyRef, ALPN: item.TLS.ALPN,
		},
		CreatedAtMs: item.CreatedAtMs, UpdatedAtMs: item.UpdatedAtMs,
	}
}

func (s *server) listInbounds(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	items, err := s.cfg.InboundQuery.List(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]inboundDTO, 0, len(items))
	for _, item := range items {
		out = append(out, toInboundDTO(item))
	}
	response := gin.H{"inbounds": out}
	if nodeID != "" {
		generation, err := s.cfg.InboundQuery.Generation(c.Request.Context(), nodeID)
		if err != nil {
			mapError(c, err)
			return
		}
		response["desired_generation"] = generation
	}
	c.JSON(http.StatusOK, response)
}

func (s *server) getInbound(c *gin.Context) {
	item, err := s.cfg.InboundQuery.Find(c.Request.Context(), c.Param("id"))
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, toInboundDTO(*item))
}

// inboundCreateRequest is the only accepted inbound creation body.
type inboundCreateRequest struct {
	NodeID         string          `json:"node_id"`
	Tag            string          `json:"tag"`
	Protocol       string          `json:"protocol"`
	ListenAddress  string          `json:"listen_address"`
	ListenPort     uint32          `json:"listen_port"`
	AdvertisedPort *uint32         `json:"advertised_port"`
	Enabled        bool            `json:"enabled"`
	TLS            inboundTLSInput `json:"tls"`
}

func (s *server) createInbound(c *gin.Context) {
	var req inboundCreateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	s.createInboundRequest(c, req)
}

func (s *server) createInboundRequest(c *gin.Context, req inboundCreateRequest) {
	created, err := s.cfg.Inbounds.Create(c.Request.Context(), inbound.CreateRequest{
		NodeID: req.NodeID, Tag: req.Tag,
		Protocol:      core.Protocol(strings.ToUpper(strings.TrimSpace(req.Protocol))),
		ListenAddress: req.ListenAddress, Port: req.ListenPort,
		AdvertisedPort: req.AdvertisedPort, Enabled: req.Enabled,
		TLS: req.TLS.toTLSRef(),
	})
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "inbound.create", "inbound", "", map[string]any{
			"node_id": req.NodeID, "tag": req.Tag, "error_code": inboundErrorCode(err),
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "inbound.create", "inbound", created.ID, map[string]any{
		"node_id": created.NodeID, "inbound_id": created.ID, "tag": created.Tag,
		"protocol": string(created.Protocol), "generation": created.DesiredGeneration,
	})
	if strings.HasPrefix(c.Request.URL.Path, "/api/v2/") {
		op, ok := s.startStructuralApply(c, created.NodeID, "INBOUND")
		if !ok {
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"inbound": toInboundDTO(*created), "operation": toConfigApplyDTO(op)})
		return
	}
	c.JSON(http.StatusCreated, toInboundDTO(*created))
}

// inboundUpdateRequest patches an inbound. Fields are pointers so an omitted
// field is distinguishable from a zero value.
type inboundUpdateRequest struct {
	ExpectedRevision int64            `json:"expected_revision"`
	Tag              *string          `json:"tag"`
	ListenAddress    *string          `json:"listen_address"`
	ListenPort       *uint32          `json:"listen_port"`
	AdvertisedPort   *uint32          `json:"advertised_port"`
	Enabled          *bool            `json:"enabled"`
	TLS              *inboundTLSInput `json:"tls"`
}

func (s *server) updateInbound(c *gin.Context) {
	var req inboundUpdateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	if req.ExpectedRevision <= 0 {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "expected_revision is required")
		return
	}
	update := inbound.UpdateRequest{
		ID: c.Param("id"), ExpectedRevision: req.ExpectedRevision,
		Tag: req.Tag, ListenAddress: req.ListenAddress, Port: req.ListenPort,
		AdvertisedPort: req.AdvertisedPort, Enabled: req.Enabled,
	}
	if req.TLS != nil {
		ref := req.TLS.toTLSRef()
		update.TLS = &ref
	}
	updated, err := s.cfg.Inbounds.Update(c.Request.Context(), update)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "inbound.update", "inbound", c.Param("id"), map[string]any{
			"inbound_id": c.Param("id"), "error_code": inboundErrorCode(err),
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "inbound.update", "inbound", updated.ID, map[string]any{
		"node_id": updated.NodeID, "inbound_id": updated.ID, "tag": updated.Tag,
		"protocol": string(updated.Protocol), "revision": updated.Revision,
		"generation": updated.DesiredGeneration,
	})
	if strings.HasPrefix(c.Request.URL.Path, "/api/v2/") {
		op, ok := s.startStructuralApply(c, updated.NodeID, "INBOUND")
		if !ok {
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"inbound": toInboundDTO(*updated), "operation": toConfigApplyDTO(op)})
		return
	}
	c.JSON(http.StatusOK, toInboundDTO(*updated))
}

func (s *server) deleteInbound(c *gin.Context) {
	id := c.Param("id")
	rawRevision := strings.TrimSpace(c.Query("expected_revision"))
	revision, err := strconv.ParseInt(rawRevision, 10, 64)
	if err != nil || revision <= 0 {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "expected_revision is required")
		return
	}
	if err := s.cfg.Inbounds.Delete(c.Request.Context(), id, revision); err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "inbound.delete", "inbound", id, map[string]any{
			"inbound_id": id, "error_code": inboundErrorCode(err),
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "inbound.delete", "inbound", id, map[string]any{
		"inbound_id": id,
	})
	if strings.HasPrefix(c.Request.URL.Path, "/api/v2/") {
		op, ok := s.startStructuralApply(c, c.Param("node_id"), "INBOUND")
		if !ok {
			return
		}
		c.JSON(http.StatusAccepted, gin.H{"operation": toConfigApplyDTO(op)})
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *server) startStructuralApply(c *gin.Context, nodeID, source string) (*configapply.Operation, bool) {
	if s.cfg.EffectiveConfig == nil || s.cfg.ConfigApplies == nil {
		writeError(c, http.StatusServiceUnavailable, "CONFIG_APPLY_UNAVAILABLE", "configuration apply is unavailable")
		return nil, false
	}
	doc, err := s.cfg.EffectiveConfig.Get(c.Request.Context(), nodeID)
	if err != nil {
		mapError(c, err)
		return nil, false
	}
	op, err := s.cfg.ConfigApplies.Apply(c.Request.Context(), configapply.Request{
		NodeID: nodeID, Editable: doc.EditableContent, ExpectedDesiredSHA256: doc.DesiredSHA256,
		ExpectedAppliedSHA256: doc.AppliedSHA256, ActorID: adminID(c), Source: source,
	})
	if err != nil {
		if errors.Is(err, config.ErrEffectiveConflict) || errors.Is(err, configapply.ErrApplyInProgress) {
			writeError(c, http.StatusConflict, "CONFIG_CONFLICT", "the configuration changed or another apply is running")
		} else {
			mapError(c, err)
		}
		return nil, false
	}
	go func(id string) { _ = s.cfg.ConfigApplies.Run(context.Background(), id) }(op.ID)
	return op, true
}

// inboundErrorCode maps an error to a fixed audit/log code without details.
func inboundErrorCode(err error) string {
	switch {
	case errors.Is(err, inbound.ErrRevisionConflict):
		return "REVISION_CONFLICT"
	case errors.Is(err, inbound.ErrInUse):
		return "INBOUND_IN_USE"
	case errors.Is(err, core.ErrNotFound):
		return "NOT_FOUND"
	case errors.Is(err, core.ErrAlreadyExists):
		return "ALREADY_EXISTS"
	case errors.Is(err, core.ErrInvalidArgument):
		return "INVALID_ARGUMENT"
	case errors.Is(err, core.ErrDegraded):
		return "DEGRADED"
	}
	return "INBOUND_MUTATION_FAILED"
}
