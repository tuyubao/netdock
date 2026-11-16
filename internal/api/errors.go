// Package api exposes the authenticated Phase 1 REST surface. Handlers are
// thin: every mutation delegates to one application service and appends a
// redacted audit event. Responses never carry a credential, a session token,
// a fingerprint, a private key, or an internal filesystem path.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/config"
	"netdock/internal/control"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/diagnostic"
	"netdock/internal/inbound"
	"netdock/internal/monitoring"
	"netdock/internal/nodes"
	"netdock/internal/policy"
	"netdock/internal/subscription"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// maxBodyBytes bounds every request body.
const maxBodyBytes = 1 << 20

// apiError is the JSON error envelope.
type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

// writeError renders a sanitized error. Internal details and remote output
// are never included; validation details are mapped to fixed messages.
func writeError(c *gin.Context, status int, code, message string) {
	requestID := ulid.Make().String()
	c.Header("X-Request-ID", requestID)
	c.AbortWithStatusJSON(status, gin.H{"error": apiError{
		Code: code, Message: message, RequestID: requestID,
	}})
}

// mapError maps application error classes to HTTP statuses and fixed
// messages.
func mapError(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "INTERNAL", "the request could not be completed"
	switch {
	case errors.Is(err, core.ErrInvalidArgument):
		status, code, message = http.StatusBadRequest, "INVALID_ARGUMENT", "the request is invalid"
	case errors.Is(err, core.ErrPermissionDenied):
		status, code, message = http.StatusForbidden, "FORBIDDEN", "the operation is not permitted"
	case errors.Is(err, core.ErrNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the requested resource does not exist"
	case errors.Is(err, core.ErrAlreadyExists):
		status, code, message = http.StatusConflict, "ALREADY_EXISTS", "the resource already exists"
	case errors.Is(err, core.ErrDegraded):
		status, code, message = http.StatusConflict, "DEGRADED", "the node is degraded; new mutations are blocked until it is resolved"
	case errors.Is(err, deployment.ErrDeploymentInProgress):
		status, code, message = http.StatusConflict, "DEPLOYMENT_IN_PROGRESS", "another deployment is in progress"
	case errors.Is(err, deployment.ErrActiveHashMismatch):
		status, code, message = http.StatusConflict, "ACTIVE_HASH_MISMATCH", "the active configuration changed"
	case errors.Is(err, deployment.ErrInvalidRollbackRevision):
		status, code, message = http.StatusConflict, "INVALID_ROLLBACK_REVISION", "the selected revision is not a release of this node"
	case errors.Is(err, deployment.ErrRollbackToActive):
		status, code, message = http.StatusConflict, "ROLLBACK_TO_ACTIVE", "the selected revision is already active"
	case errors.Is(err, deployment.ErrNoRollbackRevision),
		errors.Is(err, deployment.ErrUnknownActiveContent),
		errors.Is(err, deployment.ErrInvalidTransition),
		errors.Is(err, deployment.ErrOwnershipLost):
		status, code, message = http.StatusConflict, "DEPLOYMENT_CONFLICT", "the deployment state does not allow this request"
	case errors.Is(err, config.ErrValidationFailed):
		status, code, message = http.StatusBadRequest, "VALIDATION_FAILED", "the configuration is invalid"
	case errors.Is(err, config.ErrRevisionConflict), errors.Is(err, config.ErrNothingToAdopt),
		errors.Is(err, inbound.ErrRevisionConflict):
		status, code, message = http.StatusConflict, "REVISION_CONFLICT", "the configuration revision conflicts with the current state"
	case errors.Is(err, user.ErrOperationStale):
		status, code, message = http.StatusConflict, "OPERATION_STALE", "the operation belongs to an older desired generation"
	case errors.Is(err, user.ErrOperationNotRetryable):
		status, code, message = http.StatusConflict, "OPERATION_NOT_RETRYABLE", "only a retryable or failed operation can be retried"
	case errors.Is(err, auth.ErrLastOwner):
		status, code, message = http.StatusConflict, "LAST_OWNER", "the last owner cannot be removed or demoted"
	case errors.Is(err, auth.ErrAdminNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the administrator does not exist"
	case errors.Is(err, auth.ErrInvalidRole):
		status, code, message = http.StatusBadRequest, "INVALID_ROLE", "the administrator role is invalid"
	case errors.Is(err, auth.ErrAdminExists):
		status, code, message = http.StatusConflict, "ALREADY_EXISTS", "the administrator already exists"
	case errors.Is(err, audit.ErrInvalidQuery), errors.Is(err, traffic.ErrInvalidReportQuery):
		status, code, message = http.StatusBadRequest, "INVALID_QUERY", "the query violates the reviewed bounds"
	case errors.Is(err, control.ErrRemoteNodeUnavailable), errors.Is(err, control.ErrAgentUnauthorized):
		status, code, message = http.StatusConflict, "NODE_NOT_AGENT_MANAGED", "the node is not an active Agent-managed node"
	case errors.Is(err, control.ErrRemoteDeploymentLive):
		status, code, message = http.StatusConflict, "DEPLOYMENT_IN_PROGRESS", "another remote deployment is in progress"
	case errors.Is(err, control.ErrRemoteActiveMismatch):
		status, code, message = http.StatusConflict, "ACTIVE_HASH_MISMATCH", "the active configuration changed"
	case errors.Is(err, control.ErrRemoteRevisionInvalid):
		status, code, message = http.StatusConflict, "INVALID_ROLLBACK_REVISION", "the selected revision is not a release of this node"
	case errors.Is(err, control.ErrNodeNotFound), errors.Is(err, control.ErrCertificateNotFound),
		errors.Is(err, control.ErrCommandNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the requested control resource does not exist"
	case errors.Is(err, control.ErrNodeExists):
		status, code, message = http.StatusConflict, "NODE_EXISTS", "a node with this name already exists"
	case errors.Is(err, control.ErrNodeInUse):
		status, code, message = http.StatusConflict, "NODE_IN_USE", "the node still owns inbounds or revisions"
	case errors.Is(err, control.ErrEnrollmentNotFound):
		status, code, message = http.StatusNotFound, "ENROLLMENT_NOT_FOUND", "the enrollment token is not available"
	case errors.Is(err, control.ErrInvalidCSR):
		status, code, message = http.StatusBadRequest, "INVALID_CSR", "the certificate request is invalid or not bound to the node"
	case errors.Is(err, control.ErrAgentUnauthorized):
		status, code, message = http.StatusForbidden, "AGENT_UNAUTHORIZED", "the agent identity is not authorized"
	case errors.Is(err, control.ErrCommandNodeMismatch):
		status, code, message = http.StatusForbidden, "NODE_MISMATCH", "the command belongs to another node"
	case errors.Is(err, control.ErrCommandTerminal):
		status, code, message = http.StatusConflict, "COMMAND_TERMINAL", "a different terminal result is already recorded"
	case errors.Is(err, control.ErrCommandState), errors.Is(err, control.ErrCommandPayload):
		status, code, message = http.StatusConflict, "COMMAND_STATE", "the command does not accept this request"
	case errors.Is(err, diagnostic.ErrBusy):
		status, code, message = http.StatusConflict, "DIAGNOSTIC_BUSY", "too many diagnostics are running"
	case errors.Is(err, diagnostic.ErrInvalidKind):
		status, code, message = http.StatusBadRequest, "INVALID_KIND", "the diagnostic kind is invalid"
	case errors.Is(err, diagnostic.ErrTargetUnavailable), errors.Is(err, diagnostic.ErrInvalidTarget):
		status, code, message = http.StatusBadRequest, "DIAGNOSTIC_TARGET", "the controlled diagnostic target is unavailable"
	case errors.Is(err, monitoring.ErrEventNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the event does not exist"
	case errors.Is(err, monitoring.ErrEventResolved):
		status, code, message = http.StatusConflict, "EVENT_RESOLVED", "the event is already resolved"
	case errors.Is(err, monitoring.ErrInvalidFilter):
		status, code, message = http.StatusBadRequest, "INVALID_QUERY", "the event filter is invalid"
	case errors.Is(err, policy.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the user does not exist"
	case errors.Is(err, policy.ErrInvalidAction):
		status, code, message = http.StatusBadRequest, "INVALID_ACTION", "the policy action is invalid"
	case errors.Is(err, subscription.ErrTokenNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the subscription does not exist"
	case errors.Is(err, subscription.ErrInvalidFormat):
		status, code, message = http.StatusBadRequest, "INVALID_FORMAT", "the subscription format is invalid"
	case errors.Is(err, subscription.ErrUserInactive):
		status, code, message = http.StatusConflict, "SUBSCRIPTION_USER_INACTIVE", "the user cannot receive a subscription"
	case errors.Is(err, subscription.ErrInvalidExpiry):
		status, code, message = http.StatusBadRequest, "INVALID_EXPIRY", "the subscription expiry must be in the future"
	case errors.Is(err, subscription.ErrConfigRevisionConflict):
		status, code, message = http.StatusConflict, "REVISION_CONFLICT", "the subscription configuration changed"
	case errors.Is(err, nodes.ErrNodeNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "the node does not exist"
	case errors.Is(err, nodes.ErrInvalidHost):
		status, code, message = http.StatusBadRequest, "INVALID_HOST", "the advertised host is not a public DNS name or IP literal"
	case errors.Is(err, inbound.ErrInUse):
		status, code, message = http.StatusConflict, "INBOUND_IN_USE", "the inbound is referenced by user credentials and cannot be deleted"
	case errors.Is(err, coordination.ErrLeaseHeld):
		status, code, message = http.StatusConflict, "BUSY", "another mutation is in progress"
	case errors.Is(err, coordination.ErrLeaseLost), errors.Is(err, coordination.ErrGenerationChanged):
		status, code, message = http.StatusConflict, "STALE_STATE", "the request is based on stale state"
	case errors.Is(err, core.ErrVersionMismatch):
		status, code, message = http.StatusServiceUnavailable, "VERSION_MISMATCH", "the core version is not verified"
	case errors.Is(err, core.ErrUnsupported):
		status, code, message = http.StatusBadRequest, "UNSUPPORTED", "the operation is not supported"
	case errors.Is(err, core.ErrDeadlineExceeded), errors.Is(err, core.ErrUnavailable):
		status, code, message = http.StatusServiceUnavailable, "UNAVAILABLE", "the core is not available"
	case errors.Is(err, core.ErrIncompleteRuntimeView):
		status, code, message = http.StatusServiceUnavailable, "INCOMPLETE_RUNTIME", "the runtime view is incomplete"
	}
	writeError(c, status, code, message)
}

// decodeJSON decodes a bounded body and rejects unknown fields, so a request
// can never smuggle a gRPC address, systemd unit, command, or file path
// into a handler.
func decodeJSON(c *gin.Context, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("unexpected trailing data")
	}
	// Reject a second JSON document.
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

// requestID returns the request identifier for audit correlation.
func requestID(c *gin.Context) string {
	if value := c.GetHeader("X-Request-ID"); value != "" {
		return value
	}
	return ulid.Make().String()
}
