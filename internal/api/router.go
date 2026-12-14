package api

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/config"
	"netdock/internal/control"
	"netdock/internal/deployment"
	"netdock/internal/diagnostic"
	"netdock/internal/monitoring"
	"netdock/internal/operations"
	"netdock/internal/policy"
	"netdock/internal/subscription"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// UserMutations is the application service the user endpoints delegate to.
type UserMutations interface {
	Create(ctx context.Context, req user.CreateRequest) (*user.Operation, error)
	ReplaceInbounds(ctx context.Context, userID, nodeID string, inboundIDs []string) ([]*user.Operation, error)
	Suspend(ctx context.Context, userID string) ([]*user.Operation, error)
	Resume(ctx context.Context, userID string) ([]*user.Operation, error)
	Revoke(ctx context.Context, userID string, mode user.RevokeMode) ([]*user.Operation, error)
	Rotate(ctx context.Context, userID, secret string) ([]*user.Operation, error)
}

// Deployer is the deployment service the config endpoints delegate to.
type Deployer interface {
	Publish(ctx context.Context, req deployment.Request) (*deployment.Deployment, error)
}

// Rollbacker deploys a selected historical RELEASE revision.
type Rollbacker interface {
	Rollback(ctx context.Context, req deployment.RollbackRequest) (*deployment.Deployment, error)
}

// OperatorActions exposes the bounded recovery actions.
type OperatorActions interface {
	Restart(ctx context.Context, nodeID string) (*operations.RestartResult, error)
	Reconcile(ctx context.Context, nodeID string) (*user.ReconcileReport, error)
	RetryOperation(ctx context.Context, operationID string) (*user.Operation, error)
}

// SystemStatusProvider exposes the truthful system and worker state.
type SystemStatusProvider interface {
	Status(ctx context.Context) (*operations.SystemStatus, error)
	Workers(ctx context.Context) ([]operations.WorkerState, error)
}

// RouterConfig wires the API to application services. Every dependency is
// required; a missing one would silently disable a security or truthfulness
// control.
type RouterConfig struct {
	DB                *sql.DB
	Users             UserMutations
	UserQuery         *user.Repository
	Traffic           *traffic.Repository
	Store             *config.Store
	Nodes             NodeQueries
	NodeMutations     NodeMutations
	Subscriptions     *subscription.Service
	Policies          *policy.Service
	Monitor           *monitoring.Service
	Webhooks          *monitoring.WebhookStore
	Diagnostics       *diagnostic.Service
	ControlNodes      *control.NodeService
	ControlEnrollment *control.EnrollmentService
	Commands          *control.CommandService
	Remote            *control.RemoteService
	Deployer          Deployer
	Rollbacker        Rollbacker
	DeploymentQuery   *deployment.Repository
	Inbounds          InboundMutations
	InboundQuery      InboundQueries
	Drafts            *config.DraftService
	EffectiveConfig   EffectiveConfigReader
	ConfigApplies     ConfigApplyService
	Operations        OperatorActions
	System            SystemStatusProvider
	Admins            *auth.AdminRepository
	Sessions          *auth.SessionManager
	Limiter           *auth.LoginLimiter
	Readiness         ReadinessProvider
	AgentRuntime      AgentRuntimeReadiness
	Audits            *audit.Repository
	Logger            *slog.Logger
	// SubscriptionIPLimiter and SubscriptionTokenLimiter bound the public
	// subscription endpoint. Defaults are installed when nil.
	SubscriptionIPLimiter    *subscription.RateLimiter
	SubscriptionTokenLimiter *subscription.RateLimiter
	// ControlMode marks the v1 API as a bounded compatibility layer for the
	// in-place migrated node.
	ControlMode      bool
	ManagementNodeID string
	// AllowInsecureCookies permits a non-Secure session cookie. It exists
	// only for local development and automated tests; production
	// composition must leave it false.
	AllowInsecureCookies bool
}

// AgentRuntimeReadiness reports whether a node has a fresh Agent observation.
type AgentRuntimeReadiness interface {
	Ready(ctx context.Context, nodeID string) (bool, string)
}

type server struct {
	cfg RouterConfig
}

// NewRouter returns the Gin engine of the Phase 1 API.
func NewRouter(cfg RouterConfig) (*gin.Engine, error) {
	switch {
	case cfg.DB == nil:
		return nil, errors.New("api: database is required")
	case cfg.Users == nil:
		return nil, errors.New("api: user service is required")
	case cfg.UserQuery == nil:
		return nil, errors.New("api: user query is required")
	case cfg.Traffic == nil:
		return nil, errors.New("api: traffic repository is required")
	case cfg.Store == nil:
		return nil, errors.New("api: revision store is required")
	case cfg.Nodes == nil:
		return nil, errors.New("api: node query is required")
	case cfg.NodeMutations == nil:
		return nil, errors.New("api: node mutation service is required")
	case cfg.Subscriptions == nil:
		return nil, errors.New("api: subscription service is required")
	case cfg.Policies == nil:
		return nil, errors.New("api: policy service is required")
	case cfg.Monitor == nil:
		return nil, errors.New("api: monitor service is required")
	case cfg.Webhooks == nil:
		return nil, errors.New("api: webhook store is required")
	case cfg.Diagnostics == nil:
		return nil, errors.New("api: diagnostic service is required")
	case cfg.ControlNodes == nil:
		return nil, errors.New("api: control node service is required")
	case cfg.ControlEnrollment == nil:
		return nil, errors.New("api: enrollment service is required")
	case cfg.Commands == nil:
		return nil, errors.New("api: command service is required")
	case cfg.Remote == nil:
		return nil, errors.New("api: remote service is required")
	case cfg.Deployer == nil:
		return nil, errors.New("api: deployment service is required")
	case cfg.Rollbacker == nil:
		return nil, errors.New("api: rollback service is required")
	case cfg.DeploymentQuery == nil:
		return nil, errors.New("api: deployment query is required")
	case cfg.Inbounds == nil:
		return nil, errors.New("api: inbound service is required")
	case cfg.InboundQuery == nil:
		return nil, errors.New("api: inbound query is required")
	case cfg.Drafts == nil:
		return nil, errors.New("api: draft service is required")
	case cfg.Operations == nil:
		return nil, errors.New("api: operator actions are required")
	case cfg.System == nil:
		return nil, errors.New("api: system status provider is required")
	case cfg.Admins == nil:
		return nil, errors.New("api: admin repository is required")
	case cfg.Sessions == nil:
		return nil, errors.New("api: session manager is required")
	case cfg.Limiter == nil:
		return nil, errors.New("api: login limiter is required")
	case cfg.Readiness == nil:
		return nil, errors.New("api: readiness provider is required")
	}
	if !cfg.Sessions.Secure() && !cfg.AllowInsecureCookies {
		return nil, errors.New("api: the session cookie must be Secure outside local development")
	}
	if cfg.SubscriptionIPLimiter == nil {
		cfg.SubscriptionIPLimiter = subscription.NewRateLimiter(30, time.Minute, 10000)
	}
	if cfg.SubscriptionTokenLimiter == nil {
		cfg.SubscriptionTokenLimiter = subscription.NewRateLimiter(60, time.Minute, 10000)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg.Logger = logger
	s := &server{cfg: cfg}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	// Trust only the direct peer: X-Forwarded-For must not let a client
	// evade the login rate limiter or forge its source address.
	_ = engine.SetTrustedProxies(nil)
	engine.Use(gin.CustomRecovery(func(c *gin.Context, _ any) {
		writeError(c, http.StatusInternalServerError, "INTERNAL", "the request could not be completed")
	}))
	engine.Use(securityHeaders())

	engine.GET("/health/live", liveHandler)
	engine.GET("/health/ready", s.readyHandler)
	engine.GET("/s/:token", s.subscriptionLanding)

	api := engine.Group("/api/v1")
	if cfg.ControlMode {
		api.Use(func(c *gin.Context) {
			c.Header("Deprecation", "true")
			c.Header("Sunset", "Wed, 30 Jun 2027 00:00:00 GMT")
			c.Header("Link", `</api/v2/nodes>; rel="successor-version"`)
			c.Next()
		})
	}
	api.POST("/auth/login", s.login)
	api.POST("/auth/logout", auth.Middleware(cfg.Sessions), auth.RequireCSRF(cfg.Sessions), s.logout)
	api.GET("/subscriptions/public/:token", s.publicSubscription)

	authenticated := api.Group("")
	authenticated.Use(auth.Middleware(cfg.Sessions), auth.RequireCSRF(cfg.Sessions), auth.RequireAdmin(cfg.Admins), auth.RequirePasswordChangeCompleted())
	authenticated.GET("/auth/me", s.me)
	authenticated.GET("/portal", s.portalOverview)
	authenticated.POST("/portal/change-password", s.changeOwnPassword)
	authenticated.POST("/portal/subscriptions/current", s.portalSubscriptions)
	authenticated.POST("/portal/subscriptions", s.createPortalSubscription)
	authenticated.POST("/portal/subscriptions/:id/rotate", s.rotatePortalSubscription)
	authenticated.DELETE("/portal/subscriptions/:id", s.revokePortalSubscription)
	protected := authenticated.Group("")
	protected.Use(auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), idempotencyMiddleware(cfg.DB))
	if cfg.ControlMode {
		protected.Use(rejectControlV1NodeMutations())
	}
	protected.GET("/nodes", s.listNodes)
	protected.GET("/subscriptions", s.listSubscriptions)
	protected.GET("/subscriptions/:id/url", s.subscriptionURL)
	protected.GET("/subscription-config", s.getSubscriptionConfig)
	protected.PUT("/subscription-config", auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.updateSubscriptionConfig)
	protected.POST("/subscription-config/validate", auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.validateSubscriptionConfig)
	protected.POST("/subscription-config/preview", auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.previewSubscriptionConfig)
	protected.POST("/subscription-config/source/render", auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.renderSubscriptionConfigSource)
	protected.POST("/subscription-config/source/parse", auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.parseSubscriptionConfigSource)
	protected.POST("/subscriptions", s.createSubscription)
	protected.POST("/subscriptions/:id/rotate", s.rotateSubscription)
	protected.DELETE("/subscriptions/:id", s.revokeSubscription)
	protected.GET("/subscriptions/:id/preview",
		auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.previewSubscription)
	protected.PATCH("/nodes/:id", s.updateNode)
	protected.GET("/users", s.listUsers)
	protected.GET("/announcements", s.listAnnouncements)
	protected.POST("/announcements", s.createAnnouncement)
	protected.PATCH("/announcements/:id", s.updateAnnouncement)
	protected.DELETE("/announcements/:id", s.deleteAnnouncement)
	protected.GET("/client-downloads", s.listClientDownloads)
	protected.POST("/client-downloads", s.createClientDownload)
	protected.PATCH("/client-downloads/:id", s.updateClientDownload)
	protected.PUT("/client-downloads/:id/guide", s.updateClientGuide)
	protected.DELETE("/client-downloads/:id", s.deleteClientDownload)
	protected.POST("/users", s.createUser)
	protected.POST("/users/:id/suspend", s.suspendUser)
	protected.POST("/users/:id/resume", s.resumeUser)
	protected.POST("/users/:id/revoke", s.revokeUser)
	protected.POST("/users/:id/rotate", s.rotateUser)
	protected.PATCH("/users/:id/policy", s.updateUserPolicy)
	protected.PATCH("/users/:id/account", s.updateUserAccount)
	protected.POST("/users/:id/reset-password", s.resetUserPassword)
	protected.DELETE("/users/:id", s.archiveUser)
	protected.GET("/policies", s.listPolicies)
	protected.GET("/policies/:user_id/actions", s.listPolicyActions)
	protected.GET("/monitor/events", s.listMonitorEvents)
	protected.POST("/monitor/events/:id/ack", s.acknowledgeMonitorEvent)
	protected.GET("/monitor/summary", s.monitorSummary)
	protected.GET("/diagnostics/targets", s.listDiagnosticTargets)
	protected.POST("/diagnostics", s.runDiagnostic)
	protected.GET("/diagnostics", s.listDiagnostics)
	webhookRoutes := protected.Group("/monitor/webhook")
	webhookRoutes.Use(auth.RequireRoles(auth.RoleOwner))
	webhookRoutes.GET("", s.getWebhook)
	webhookRoutes.PUT("", s.putWebhook)
	webhookRoutes.DELETE("", s.deleteWebhook)
	protected.GET("/inbounds", s.listInbounds)
	protected.GET("/inbounds/:id", s.getInbound)
	protected.POST("/inbounds", s.createInbound)
	protected.PATCH("/inbounds/:id", s.updateInbound)
	protected.DELETE("/inbounds/:id", s.deleteInbound)
	protected.GET("/config/draft",
		auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), s.getDraft)
	protected.PUT("/config/draft", s.saveDraft)
	protected.POST("/config/validate", s.validateDraft)
	protected.GET("/config/revisions", s.listRevisions)
	protected.GET("/config/revisions/:id", s.getRevision)
	protected.POST("/config/deploy", s.deployConfig)
	protected.POST("/config/rollback", s.rollbackConfig)
	protected.GET("/deployments", s.listDeployments)
	protected.GET("/runtime", s.runtimeState)
	protected.POST("/runtime/restart", s.restartCore)
	protected.POST("/runtime/reconcile", s.reconcileCore)
	protected.POST("/operations/:id/retry", s.retryOperation)
	protected.GET("/system/status", s.systemStatus)
	protected.GET("/workers", s.workerStatus)
	protected.GET("/audit-logs", s.listAuditLogs)
	protected.GET("/traffic/series", s.trafficSeries)
	protected.GET("/traffic/ranking", s.trafficRanking)
	protected.GET("/traffic/export.csv", s.trafficExportCSV)

	v2 := engine.Group("/api/v2")
	v2.Use(auth.Middleware(cfg.Sessions), auth.RequireCSRF(cfg.Sessions),
		auth.RequireAdmin(cfg.Admins), auth.RequireRoles(auth.RoleOwner, auth.RoleAdmin), idempotencyMiddleware(cfg.DB))
	v2.GET("/nodes", s.listControlNodes)
	v2.GET("/overview", s.overview)
	v2.GET("/users", s.listUsers)
	v2.POST("/users", s.createUser)
	v2.PUT("/users/:id/inbounds", s.replaceUserInbounds)
	v2.POST("/users/:id/suspend", s.suspendUser)
	v2.POST("/users/:id/resume", s.resumeUser)
	v2.POST("/users/:id/revoke", s.revokeUser)
	v2.POST("/users/:id/rotate", s.rotateUser)
	v2.GET("/nodes/:node_id/commands", s.listAgentCommands)
	v2.GET("/nodes/:node_id/status", s.nodeStatus)
	v2.GET("/nodes/:node_id/config/effective", s.getEffectiveConfig)
	v2.POST("/nodes/:node_id/config/apply", s.applyEffectiveConfig)
	v2.GET("/nodes/:node_id/config/applies/:operation_id", s.getConfigApply)
	v2.GET("/nodes/:node_id/inbounds", scopeNodeQuery(), s.listInbounds)
	v2.GET("/nodes/:node_id/inbounds/:id", s.getScopedInbound)
	v2.POST("/nodes/:node_id/inbounds", s.createScopedInbound)
	v2.PATCH("/nodes/:node_id/inbounds/:id", s.updateScopedInbound)
	v2.DELETE("/nodes/:node_id/inbounds/:id", s.deleteScopedInbound)
	v2.GET("/nodes/:node_id/users", scopeNodeQuery(), s.listUsers)
	v2.POST("/nodes/:node_id/users", s.createNodeScopedUser)
	v2.POST("/nodes/:node_id/users/:id/suspend", s.suspendNodeScopedUser)
	v2.POST("/nodes/:node_id/users/:id/resume", s.resumeNodeScopedUser)
	v2.POST("/nodes/:node_id/users/:id/revoke", s.revokeNodeScopedUser)
	v2.POST("/nodes/:node_id/users/:id/rotate", s.rotateNodeScopedUser)
	v2.GET("/nodes/:node_id/config/revisions", scopeNodeQuery(), s.listRevisions)
	v2.GET("/nodes/:node_id/config/revisions/:id", s.getScopedRevision)
	v2.GET("/nodes/:node_id/traffic/series", scopeNodeQuery(), s.trafficSeries)
	v2.GET("/nodes/:node_id/traffic/ranking", scopeNodeQuery(), s.trafficRanking)
	v2.GET("/nodes/:node_id/traffic/export.csv", scopeNodeQuery(), s.trafficExportCSV)
	v2.GET("/nodes/:node_id/events", scopeNodeQuery(), s.listMonitorEvents)
	v2.GET("/nodes/:node_id/diagnostics", scopeNodeQuery(), s.listDiagnostics)
	v2.GET("/nodes/:node_id/deployments", s.listRemoteDeployments)
	v2.POST("/nodes/:node_id/runtime/restart", s.remoteRestart)
	v2.POST("/nodes/:node_id/runtime/observe", s.remoteObserve)
	v2.POST("/nodes/:node_id/runtime/reconcile", s.remoteReconcile)
	v2.POST("/nodes/:node_id/config/deploy", s.remoteDeploy)
	v2.POST("/nodes/:node_id/config/rollback", s.remoteRollback)
	v2.POST("/nodes/:node_id/diagnostics", s.remoteDiagnostic)
	ownerV2 := v2.Group("")
	ownerV2.Use(auth.RequireRoles(auth.RoleOwner))
	ownerV2.POST("/nodes", s.createControlNode)
	ownerV2.PATCH("/nodes/:node_id", s.updateControlNode)
	ownerV2.DELETE("/nodes/:node_id", s.deleteControlNode)
	ownerV2.POST("/nodes/:node_id/enrollment-tokens", s.createEnrollmentToken)
	ownerV2.GET("/nodes/:node_id/enrollment-tokens", s.listEnrollmentTokens)
	ownerV2.DELETE("/nodes/:node_id/enrollment-tokens/:token_id", s.revokeEnrollmentToken)
	ownerV2.GET("/nodes/:node_id/certificates", s.listAgentCertificates)
	ownerV2.POST("/nodes/:node_id/certificates/:serial/revoke", s.revokeAgentCertificate)

	adminRoutes := protected.Group("/admins")
	adminRoutes.Use(auth.RequireRoles(auth.RoleOwner))
	adminRoutes.GET("", s.listAdmins)
	adminRoutes.POST("", s.createAdmin)
	adminRoutes.PATCH("/:id", s.updateAdminRole)
	adminRoutes.DELETE("/:id", s.deleteAdmin)
	return engine, nil
}

func rejectControlV1NodeMutations() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		blocked := strings.HasPrefix(path, "/api/v1/inbounds") ||
			strings.HasPrefix(path, "/api/v1/runtime/") ||
			strings.HasPrefix(path, "/api/v1/operations/") ||
			strings.HasPrefix(path, "/api/v1/config/") ||
			strings.HasPrefix(path, "/api/v1/nodes/") ||
			(path == "/api/v1/users" && c.Request.Method == http.MethodPost) ||
			isLegacyUserRuntimeMutation(path) ||
			(path == "/api/v1/diagnostics" && c.Request.Method == http.MethodPost)
		if blocked {
			writeError(c, http.StatusGone, "V1_NODE_MUTATION_REMOVED", "use the node-scoped /api/v2 endpoint")
			c.Abort()
			return
		}
		c.Next()
	}
}

func isLegacyUserRuntimeMutation(path string) bool {
	if !strings.HasPrefix(path, "/api/v1/users/") {
		return false
	}
	for _, suffix := range []string{"/suspend", "/resume", "/revoke", "/rotate"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

// securityHeaders sets conservative response headers for every route.
func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

// loginRequest is the only accepted login body.
type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *server) login(c *gin.Context) {
	var req loginRequest
	if err := decodeJSON(c, &req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "the request body is invalid")
		return
	}
	// Limit by source address, not by username: rotating usernames must not
	// bypass the login rate limit.
	if !s.cfg.Limiter.Allow(c.ClientIP()) {
		writeError(c, http.StatusTooManyRequests, "RATE_LIMITED", "too many login attempts")
		return
	}
	admin, err := s.cfg.Admins.Authenticate(c.Request.Context(), req.Username, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			s.audit(c, nil, audit.OutcomeFailure, "admin.login", "admin", "", map[string]any{
				"username": strings.TrimSpace(req.Username), "reason": "invalid credentials",
			})
			writeError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "the username or password is incorrect")
			return
		}
		mapError(c, err)
		return
	}
	session, token, csrf, err := s.cfg.Sessions.Create(c.Request.Context(), admin.ID)
	if err != nil {
		mapError(c, err)
		return
	}
	http.SetCookie(c.Writer, s.cfg.Sessions.Cookie(token))
	http.SetCookie(c.Writer, s.cfg.Sessions.CSRFCookie(csrf))
	s.audit(c, admin, audit.OutcomeSuccess, "admin.login", "admin", admin.ID, map[string]any{
		"username": admin.Username, "admin_id": admin.ID, "session_id": session.ID,
	})
	c.JSON(http.StatusOK, gin.H{
		"admin":         gin.H{"id": admin.ID, "username": admin.Username, "display_name": admin.DisplayName, "role": admin.Role, "must_change_password": admin.MustChangePassword},
		"role":          admin.Role,
		"csrf_token":    csrf,
		"expires_at_ms": session.ExpiresAtMs,
	})
}

func (s *server) logout(c *gin.Context) {
	session, _ := auth.SessionFrom(c)
	token, _ := c.Cookie(s.cfg.Sessions.CookieName())
	// Clear browser state even when the database is unavailable, so the
	// console cannot keep sending a token the server failed to revoke.
	http.SetCookie(c.Writer, s.cfg.Sessions.ClearCookie())
	http.SetCookie(c.Writer, s.cfg.Sessions.ClearCSRFCookie())
	if err := s.cfg.Sessions.Revoke(c.Request.Context(), token); err != nil {
		mapError(c, err)
		return
	}
	s.audit(c, nil, audit.OutcomeSuccess, "admin.logout", "admin", sessionAdminID(session), map[string]any{
		"session_id": sessionID(session),
	})
	c.Status(http.StatusNoContent)
}

func (s *server) me(c *gin.Context) {
	session, _ := auth.SessionFrom(c)
	admin, _ := auth.AdminFrom(c)
	response := gin.H{
		"admin_id":      sessionAdminID(session),
		"session_id":    sessionID(session),
		"expires_at_ms": sessionExpiry(session),
	}
	if admin != nil {
		response["admin"] = gin.H{"id": admin.ID, "username": admin.Username, "display_name": admin.DisplayName, "role": admin.Role, "must_change_password": admin.MustChangePassword}
		response["role"] = admin.Role
	}
	c.JSON(http.StatusOK, response)
}

// audit appends one event with only reviewed metadata keys. It never
// carries a request body, a credential, a token, or a fingerprint.
func (s *server) audit(c *gin.Context, admin *auth.Admin, outcome audit.Outcome, action, resourceType, resourceID string, details map[string]any) {
	if s.cfg.Audits == nil {
		return
	}
	event := audit.NewEvent(action, resourceType, outcome)
	event.ActorType = audit.ActorAdmin
	if admin != nil {
		event.ActorID = admin.ID
	}
	if session, ok := auth.SessionFrom(c); ok && session != nil {
		if event.ActorID == "" {
			event.ActorID = session.AdminID
		}
		if details == nil {
			details = map[string]any{}
		}
		details["session_id"] = session.ID
	}
	event.ResourceID = resourceID
	event.RequestID = requestID(c)
	event.Details = details
	if err := s.cfg.Audits.Append(c.Request.Context(), event); err != nil {
		s.cfg.Logger.Warn("audit append failed", slog.String("action", action), slog.String("error", err.Error()))
	}
}

func sessionAdminID(session *auth.Session) string {
	if session == nil {
		return ""
	}
	return session.AdminID
}

func sessionID(session *auth.Session) string {
	if session == nil {
		return ""
	}
	return session.ID
}

func sessionExpiry(session *auth.Session) int64 {
	if session == nil {
		return 0
	}
	return session.ExpiresAtMs
}
