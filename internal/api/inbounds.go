package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// inboundDTO is the read-only inbound representation; it carries no TLS
// material or filesystem path.
type inboundDTO struct {
	ID            string `json:"id"`
	NodeID        string `json:"node_id"`
	Tag           string `json:"tag"`
	Protocol      string `json:"protocol"`
	Enabled       bool   `json:"enabled"`
	ListenAddress string `json:"listen_address"`
	ListenPort    uint32 `json:"listen_port"`
}

func (s *server) listInbounds(c *gin.Context) {
	inbounds, err := s.cfg.UserQuery.ListInbounds(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	out := make([]inboundDTO, 0, len(inbounds))
	for _, inbound := range inbounds {
		out = append(out, inboundDTO{
			ID: inbound.ID, NodeID: inbound.NodeID, Tag: inbound.Tag,
			Protocol: string(inbound.Protocol), Enabled: inbound.Enabled,
			ListenAddress: inbound.ListenAddress, ListenPort: inbound.ListenPort,
		})
	}
	c.JSON(http.StatusOK, gin.H{"inbounds": out})
}
