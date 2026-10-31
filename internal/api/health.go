package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"netdock/internal/core"
)

// ReadinessProvider reports whether the backend may claim to be ready. It is
// an interface so the Task 12 startup composition can supply the full
// ordered readiness; Task 11 supplies conservative implementations only.
type ReadinessProvider interface {
	Ready(ctx context.Context) (bool, string)
}

// VersionProbe observes the running core version.
type VersionProbe interface {
	CoreVersion(ctx context.Context) (string, error)
}

// ComponentReadiness is the conservative Phase 1 readiness: the core process
// is running, the version is observed and allowed, and the StatsService
// answers. Any failure means not ready; it never guesses.
type ComponentReadiness struct {
	Controller      core.ProcessController
	Version         VersionProbe
	Stats           core.TrafficCounterReader
	AllowedVersions []string
	// Extra optionally adds a runtime completeness check (wired in Task 12).
	Extra func(ctx context.Context) error
}

// Ready reports the component readiness.
func (r *ComponentReadiness) Ready(ctx context.Context) (bool, string) {
	if r == nil || r.Controller == nil || r.Version == nil || r.Stats == nil {
		return false, "readiness dependencies are not configured"
	}
	status, err := r.Controller.Status(ctx)
	if err != nil || !status.Running || status.PID <= 0 {
		return false, "the core process is not running"
	}
	version, err := r.Version.CoreVersion(ctx)
	if err != nil {
		return false, "the core version could not be observed"
	}
	allowed := r.AllowedVersions
	if len(allowed) == 0 {
		allowed = []string{"26.10.21"}
	}
	found := false
	for _, candidate := range allowed {
		if version == candidate {
			found = true
			break
		}
	}
	if !found {
		return false, "the core version is not allowed"
	}
	if _, err := r.Stats.ReadUserCounters(ctx); err != nil {
		return false, "the StatsService is not available"
	}
	if r.Extra != nil {
		if err := r.Extra(ctx); err != nil {
			return false, "the runtime state is not complete"
		}
	}
	return true, ""
}

// liveHandler reports process liveness only; it never claims core health.
func liveHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "live"})
}

// readyHandler reports readiness through the provider.
func (s *server) readyHandler(c *gin.Context) {
	ready, reason := s.cfg.Readiness.Ready(c.Request.Context())
	if !ready {
		c.JSON(http.StatusServiceUnavailable, gin.H{"ready": false, "reason": reason})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ready": true})
}
