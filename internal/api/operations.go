package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/operations"
)

// nodeRequest is the only accepted target body of an operator action. A
// request can name a node but never a command, unit, binary or endpoint.
type nodeRequest struct {
	NodeID string `json:"node_id"`
}

func decodeOptionalNode(c *gin.Context) (string, bool) {
	if c.Request.ContentLength == 0 {
		return "", true
	}
	var req nodeRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return "", false
	}
	return req.NodeID, true
}

func (s *server) restartCore(c *gin.Context) {
	nodeID, ok := decodeOptionalNode(c)
	if !ok {
		return
	}
	result, err := s.cfg.Operations.Restart(c.Request.Context(), nodeID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "runtime.restart", "node", nodeID, map[string]any{
			"node_id": nodeID, "result": restartOutcome(result), "error_code": "RESTART_FAILED",
		})
		if result != nil {
			code := "RESTART_FAILED"
			if result.Outcome == "UNKNOWN" {
				code = "RESTART_UNKNOWN"
			}
			requestID := ulid.Make().String()
			c.Header("X-Request-ID", requestID)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
				"restart": result,
				"error": apiError{
					Code: code, RequestID: requestID,
					Message: "the restart did not produce a verified running core",
				},
			})
			return
		}
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "runtime.restart", "node", result.NodeID, map[string]any{
		"node_id": result.NodeID, "result": result.Outcome, "pid": result.ObservedPID,
	})
	c.JSON(http.StatusOK, result)
}

func restartOutcome(result *operations.RestartResult) string {
	if result == nil {
		return "FAILED"
	}
	return result.Outcome
}

// reconcileReportDTO is the redacted report of a manual reconciliation.
type reconcileReportDTO struct {
	NodeID                 string         `json:"node_id"`
	Generation             int64          `json:"generation"`
	Complete               bool           `json:"complete"`
	Created                []operationDTO `json:"created"`
	DriftWarnings          []string       `json:"drift_warnings"`
	CredentialVerification string         `json:"credential_verification"`
}

func (s *server) reconcileCore(c *gin.Context) {
	nodeID, ok := decodeOptionalNode(c)
	if !ok {
		return
	}
	report, err := s.cfg.Operations.Reconcile(c.Request.Context(), nodeID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "runtime.reconcile", "node", nodeID, map[string]any{
			"node_id": nodeID, "error_code": "RECONCILE_FAILED",
		})
		mapError(c, err)
		return
	}
	if report == nil {
		writeError(c, http.StatusServiceUnavailable, "UNAVAILABLE", "the reconciliation produced no authoritative report")
		return
	}
	created := operationsDTO(report.Created)
	if created == nil {
		created = []operationDTO{}
	}
	warnings := report.DriftWarnings
	if warnings == nil {
		warnings = []string{}
	}
	s.audit(c, nil, audit.OutcomeSuccess, "runtime.reconcile", "node", report.NodeID, map[string]any{
		"node_id": report.NodeID, "count": len(created), "generation": report.Generation,
		"result": reconciliationResult(report.Complete),
	})
	c.JSON(http.StatusOK, reconcileReportDTO{
		NodeID: report.NodeID, Generation: report.Generation, Complete: report.Complete,
		Created: created, DriftWarnings: warnings,
		CredentialVerification: report.CredentialVerification,
	})
}

func reconciliationResult(complete bool) string {
	if complete {
		return "COMPLETE"
	}
	return "INCOMPLETE"
}

func (s *server) retryOperation(c *gin.Context) {
	operationID := strings.TrimSpace(c.Param("id"))
	operation, err := s.cfg.Operations.RetryOperation(c.Request.Context(), operationID)
	if err != nil {
		s.audit(c, nil, audit.OutcomeFailure, "operation.retry", "operation", operationID, map[string]any{
			"operation_id": operationID, "error_code": "RETRY_FAILED",
		})
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "operation.retry", "operation", operation.ID, map[string]any{
		"operation_id": operation.ID, "node_id": operation.NodeID,
		"generation": operation.TargetGeneration,
	})
	c.JSON(http.StatusAccepted, toOperationDTO(operation))
}

func (s *server) systemStatus(c *gin.Context) {
	status, err := s.cfg.System.Status(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

func (s *server) workerStatus(c *gin.Context) {
	workers, err := s.cfg.System.Workers(c.Request.Context())
	if err != nil {
		mapError(c, err)
		return
	}
	if workers == nil {
		workers = []operations.WorkerState{}
	}
	c.JSON(http.StatusOK, gin.H{"workers": workers})
}
