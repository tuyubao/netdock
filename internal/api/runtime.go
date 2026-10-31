package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"netdock/internal/traffic"
)

// epochDTO exposes the epoch integrity truthfully; no traffic continuity is
// implied beyond the stored integrity/anomaly fields.
type epochDTO struct {
	ID                string  `json:"id"`
	Reason            string  `json:"reason"`
	Integrity         string  `json:"integrity"`
	Anomaly           *string `json:"anomaly_reason,omitempty"`
	OpenedAtMs        int64   `json:"opened_at_ms"`
	LastSampledAtMs   *int64  `json:"last_sampled_at_ms,omitempty"`
	IncompleteSinceMs *int64  `json:"incomplete_since_ms,omitempty"`
	ClosedAtMs        *int64  `json:"closed_at_ms,omitempty"`
}

type gapDTO struct {
	ID               string  `json:"id"`
	EpochID          string  `json:"epoch_id"`
	RuntimeKey       *string `json:"runtime_key,omitempty"`
	Reason           string  `json:"reason"`
	StartedAtMs      int64   `json:"started_at_ms"`
	EndedAtMs        *int64  `json:"ended_at_ms,omitempty"`
	LastKnownCounter *int64  `json:"last_known_counter,omitempty"`
}

func (s *server) runtimeState(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Query("node_id"))
	if nodeID == "" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "node_id is required")
		return
	}
	ready, reason := s.cfg.Readiness.Ready(c.Request.Context())
	epochs, err := s.cfg.Traffic.ListEpochs(c.Request.Context(), nodeID, 20)
	if err != nil {
		mapError(c, err)
		return
	}
	gaps, err := s.cfg.Traffic.ListGaps(c.Request.Context(), nodeID, 20)
	if err != nil {
		mapError(c, err)
		return
	}
	epochViews := make([]epochDTO, 0, len(epochs))
	for _, epoch := range epochs {
		epochViews = append(epochViews, epochDTO{
			ID: epoch.ID, Reason: epoch.Reason, Integrity: epoch.Integrity,
			Anomaly: epoch.Anomaly, OpenedAtMs: epoch.OpenedAtMs,
			LastSampledAtMs:   epoch.LastSampledAtMs,
			IncompleteSinceMs: epoch.IncompleteSinceMs, ClosedAtMs: epoch.ClosedAtMs,
		})
	}
	gapViews := make([]gapDTO, 0, len(gaps))
	for _, gap := range gaps {
		gapViews = append(gapViews, gapToDTO(gap))
	}
	c.JSON(http.StatusOK, gin.H{
		"runtime_available": ready,
		"readiness_reason":  reason,
		"epochs":            epochViews,
		"gaps":              gapViews,
	})
}

func gapToDTO(gap traffic.Gap) gapDTO {
	return gapDTO{
		ID: gap.ID, EpochID: gap.EpochID, RuntimeKey: gap.RuntimeKey,
		Reason: gap.Reason, StartedAtMs: gap.StartedAtMs,
		EndedAtMs: gap.EndedAtMs, LastKnownCounter: gap.LastKnownCounter,
	}
}
