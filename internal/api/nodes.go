package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/nodes"
)

// NodeQueries is the read-only node metadata surface.
type NodeQueries interface {
	List(ctx context.Context) ([]nodes.Node, error)
	Find(ctx context.Context, id string) (*nodes.Node, error)
}

// NodeMutations is the node metadata mutation surface.
type NodeMutations interface {
	SetAdvertisedHost(ctx context.Context, id, host string) (*nodes.Node, error)
}

type nodeDTO struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	CoreType           string `json:"core_type"`
	AdvertisedHost     string `json:"advertised_host,omitempty"`
	DesiredGeneration  int64  `json:"desired_generation"`
	ObservedGeneration int64  `json:"observed_generation"`
	Status             string `json:"status"`
	CreatedAtMs        int64  `json:"created_at_ms"`
	UpdatedAtMs        int64  `json:"updated_at_ms"`
}

func toNodeDTO(node nodes.Node) nodeDTO {
	return nodeDTO{
		ID: node.ID, Name: node.Name, CoreType: node.CoreType,
		AdvertisedHost:    node.AdvertisedHost,
		DesiredGeneration: node.DesiredGeneration, ObservedGeneration: node.ObservedGeneration,
		Status: node.Status, CreatedAtMs: node.CreatedAtMs, UpdatedAtMs: node.UpdatedAtMs,
	}
}

func (s *server) listNodes(c *gin.Context) {
	items, err := s.cfg.Nodes.List(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]nodeDTO, 0, len(items))
	for _, item := range items {
		out = append(out, toNodeDTO(item))
	}
	c.JSON(http.StatusOK, gin.H{"nodes": out})
}

// nodeUpdateRequest is the only accepted node metadata patch.
type nodeUpdateRequest struct {
	AdvertisedHost string `json:"advertised_host"`
}

func (s *server) updateNode(c *gin.Context) {
	var req nodeUpdateRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	nodeID := c.Param("id")
	updated, err := s.cfg.NodeMutations.SetAdvertisedHost(c.Request.Context(), nodeID, req.AdvertisedHost)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "node.update", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "NODE_UPDATE_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "node.update", "node", updated.ID, map[string]any{
		"node_id": updated.ID, "advertised_host": updated.AdvertisedHost,
	})
	c.JSON(http.StatusOK, toNodeDTO(*updated))
}
