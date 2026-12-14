package bootstrap

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"netdock/internal/api"
	"netdock/internal/audit"
	"netdock/internal/auth"
	"netdock/internal/config"
	"netdock/internal/configapply"
	"netdock/internal/control"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/diagnostic"
	"netdock/internal/health"
	"netdock/internal/inbound"
	"netdock/internal/monitoring"
	"netdock/internal/nodes"
	"netdock/internal/operations"
	"netdock/internal/policy"
	"netdock/internal/process"
	"netdock/internal/secret"
	"netdock/internal/subscription"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

// Loop intervals of the supervised background workers. They are package
// constants, not operator input: a request can never change how NetDock
// schedules its own work.
const (
	operationLoopInterval       = time.Second
	reconcileLoopInterval       = 30 * time.Second
	recoveryLoopInterval        = 30 * time.Second
	coreMonitorInterval         = 10 * time.Second
	sessionCleanupInterval      = time.Hour
	trafficBatchCleanupInterval = time.Hour
	trafficBatchRetention       = 7 * 24 * time.Hour
	policyLoopInterval          = 30 * time.Second
	monitorLoopInterval         = 15 * time.Second
	// Remote user changes cross two control-plane loops: dispatch and result
	// convergence. Keep both interactive so a confirmed save does not inherit
	// several seconds of scheduler latency.
	remoteControlLoopInterval = 250 * time.Millisecond
)

// App owns process composition and lifecycle: database, keys, authentication,
// REST API, background workers, traffic collection, process control and
// health checks. Task 12 wires them in the architecture-defined order.
type App struct {
	cfg    Config
	logger *slog.Logger
	state  *StartupState

	db            *sql.DB
	store         *config.Store
	users         *user.Repository
	userSvc       *user.Service
	inbounds      *inbound.Service
	sessions      *auth.SessionManager
	coord         *coordination.Coordinator
	deployRepo    *deployment.Repository
	controller    core.ProcessController
	identity      traffic.ProcessIdentityProbe
	epochs        *traffic.EpochManager
	trafficDB     *traffic.Repository
	trafficIngest *control.TrafficIngest
	collector     *traffic.Collector
	worker        *user.OperationWorker
	reconciler    *user.Reconciler
	checkpoint    *config.Checkpointer
	deployments   *deployment.Service
	drafts        *config.DraftService
	effective     *config.EffectiveService
	configApplies api.ConfigApplyService
	subscriptions *subscription.Service
	policy        *policy.Service
	monitor       *monitoring.Service
	webhooks      *monitoring.WebhookStore
	monitorWorker *monitoring.Collector
	delivery      *monitoring.DeliveryWorker
	diagnostics   *diagnostic.Service
	controlNodes  *control.NodeService
	enrollment    *control.EnrollmentService
	agentCommands *control.CommandService
	remote        *control.RemoteService
	resultWorker  *control.ResultWorker
	operations    *operations.Service
	adapter       *xray.Adapter
	supervisor    *Supervisor
	engine        *gin.Engine
	httpServer    *http.Server
	listener      net.Listener
	agentServer   *control.AgentServer
	agentHTTP     *http.Server
	agentListener net.Listener
	controlMode   bool
	nodeID        string
	deps          RuntimeDeps
}

// RuntimeDeps injects alternate process implementations for an isolated
// end-to-end test. Production composition leaves them zero and uses systemd.
// The HTTP API can never influence these values.
type RuntimeDeps struct {
	// Controller observes/restarts the core process.
	Controller core.ProcessController
	// Identity observes the core process identity.
	Identity traffic.ProcessIdentityProbe
	// HealthServerName and HealthRootCAs configure the TLS canary trust.
	HealthServerName string
	HealthRootCAs    *x509.CertPool
}

// Config returns the validated immutable configuration the process runs with.
func (a *App) Config() Config { return a.cfg }

// NewApp validates cfg and constructs the application. External components
// are opened during Run so a configuration error is distinct from a failed
// runtime dependency.
func NewApp(cfg Config) (*App, error) {
	return NewAppWithDeps(cfg, RuntimeDeps{})
}

// NewAppWithDeps constructs the application with optional process
// implementations. Only an in-process test composition may set them; the
// production binary uses NewApp and therefore systemd.
func NewAppWithDeps(cfg Config, deps RuntimeDeps) (*App, error) {
	if err := cfg.normalizeAndValidate(); err != nil {
		return nil, fmt.Errorf("bootstrap: invalid config: %w", err)
	}
	return &App{cfg: cfg, logger: slog.Default(), state: NewStartupState(), deps: deps}, nil
}

// Run starts the composed application, serves until the context is cancelled
// or SIGTERM/SIGINT arrives, then shuts down in the architecture order. It
// never stops Xray.
func (a *App) Run(ctx context.Context) error {
	ctx, stop := signalContext(ctx)
	defer stop()

	if err := a.start(ctx); err != nil {
		a.cleanup(context.Background())
		if ctx.Err() != nil {
			// A termination signal during startup is a clean stop, not a
			// failed boot: no readiness was ever claimed.
			return nil
		}
		return err
	}

	<-ctx.Done()
	stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return a.shutdown(shutdownCtx)
}

// start runs the ordered startup.
func (a *App) start(ctx context.Context) error {
	steps := StartupSteps{
		Migrate:            a.migrateStep,
		OpenStore:          a.composeStep,
		RecoverDeployments: a.recoverDeploymentsStep,
		ObserveCore:        a.observeCoreStep,
		Checkpoint:         a.checkpointStep,
		ReconcileUsers:     a.reconcileUsersStep,
		StartWorkers: func(ctx context.Context) error {
			if a.supervisor == nil {
				return errors.New("no workers were composed")
			}
			return a.supervisor.Start(ctx)
		},
		StartHTTP: func(context.Context) error { return a.startHTTP() },
	}
	return RunStartup(ctx, steps, a.state, a.logger)
}

// migrateStep opens SQLite and applies the forward-only migrations.
func (a *App) migrateStep(ctx context.Context) error {
	db, err := database.Open(database.Config{
		Path: a.cfg.DBPath(), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		return err
	}
	if err := database.Migrate(ctx, db); err != nil {
		_ = db.Close()
		return err
	}
	a.db = db
	return nil
}

// composeStep loads the keyring and composes every service and worker. A
// missing Xray binary or adapter leaves the core-dependent services absent;
// the management API still composes.
func (a *App) composeStep(ctx context.Context) error {
	keyring, err := secret.LoadKeyring(a.cfg.KeysDir)
	if err != nil {
		return err
	}
	cipher, err := keyring.Active()
	if err != nil {
		return err
	}
	a.controlMode = a.cfg.Mode == ModeControl
	if !a.controlMode {
		var frozenValue sql.NullString
		if err := a.db.QueryRowContext(ctx, `SELECT value_json FROM system_settings WHERE key = 'standalone_frozen'`).Scan(&frozenValue); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if frozenValue.Valid {
			var frozen struct {
				Frozen bool `json:"frozen"`
			}
			if json.Unmarshal([]byte(frozenValue.String), &frozen) == nil && frozen.Frozen {
				return errors.New("standalone mode is frozen after an in-place upgrade; start control mode instead")
			}
		}
	}
	masterKey, err := secret.LoadMasterKey(filepath.Join(a.cfg.KeysDir, secret.KeyFileName(keyring.ActiveVersion())))
	if err != nil {
		return err
	}
	audits := audit.NewRepository(a.db, secret.NewRedactor())
	a.coord = coordination.NewCoordinator(a.db)
	a.deployRepo = deployment.NewRepository(a.db)
	a.users = user.NewRepository(a.db, cipher, user.HMACFingerprinter{MasterKey: masterKey})
	a.store, err = config.NewStore(config.StoreConfig{DB: a.db, Dir: filepath.Join(a.cfg.DataDir, "config")})
	if err != nil {
		return err
	}
	a.userSvc, err = user.NewService(user.ServiceConfig{
		DB: a.db, Repo: a.users, Coordinator: a.coord, Gate: a.deployRepo,
		Audits: audits, Logger: a.logger,
	})
	if err != nil {
		return err
	}
	var tlsProvider inbound.TLSProvider
	var tlsResolver *inbound.TLSResolver
	if a.controlMode {
		tlsProvider = inbound.NewReferenceTLSResolver()
	} else {
		tlsResolver, err = inbound.NewTLSResolver(a.cfg.TLSDir)
		if err != nil {
			return err
		}
		tlsProvider = tlsResolver
	}
	a.inbounds, err = inbound.NewService(inbound.ServiceConfig{
		DB: a.db, Repo: inbound.NewRepository(a.db), Coordinator: a.coord,
		Gate: a.deployRepo, TLS: tlsProvider, Logger: a.logger,
	})
	if err != nil {
		return err
	}
	var identity traffic.ProcessIdentityProbe
	if !a.controlMode {
		a.controller = a.deps.Controller
		if a.controller == nil {
			a.controller, err = process.NewSystemdController(process.ControllerConfig{})
			if err != nil {
				return err
			}
		}
		identity = a.deps.Identity
		if identity == nil {
			identity, err = process.NewSystemdIdentityReader(process.IdentityReaderConfig{})
			if err != nil {
				return err
			}
		}
		a.identity = identity
	}
	a.trafficDB = traffic.NewRepository(a.db)
	a.epochs, err = traffic.NewEpochManager(a.trafficDB, a.logger)
	if err != nil {
		return err
	}
	if !a.controlMode {
		a.nodeID = singleNodeID(ctx, a.db)
	}

	renderer := xray.NewRenderer()
	var validator *xray.CommandValidator
	var versionProbe *process.BinaryVersionProbe
	if strings.TrimSpace(a.cfg.XrayBinaryPath) != "" {
		validator, err = xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: a.cfg.XrayBinaryPath})
		if err != nil {
			a.logger.Warn("xray validator unavailable", slog.String("error", err.Error()))
			validator = nil
		}
		versionProbe, err = process.NewBinaryVersionProbe(process.VersionProbeConfig{BinaryPath: a.cfg.XrayBinaryPath})
		if err != nil {
			a.logger.Warn("xray version probe unavailable", slog.String("error", err.Error()))
			versionProbe = nil
		}
	}
	if versionProbe != nil && !a.controlMode {
		adapter, err := xray.New(xray.Config{VersionProbe: versionProbe, Logger: a.logger})
		if err != nil {
			a.logger.Warn("xray adapter unavailable", slog.String("error", err.Error()))
			a.adapter = nil
		} else {
			a.adapter = adapter
		}
	}
	if validator != nil {
		a.checkpoint, err = config.NewCheckpointer(config.CheckpointerConfig{
			Store: a.store, Renderer: renderer, Validator: validator, Logger: a.logger,
		})
		if err != nil {
			return err
		}
	}
	var statsProbe diagnostic.StatsProbe
	if a.adapter != nil {
		statsProbe = xrayStatsProbe{adapter: a.adapter}
	}
	a.diagnostics, err = diagnostic.NewService(diagnostic.ServiceConfig{
		DB: a.db, Stats: statsProbe,
	})
	if err != nil {
		return err
	}
	var draftValidator config.Validator
	if validator != nil {
		draftValidator = validator
	}
	var draftTLS config.TLSPathValidator
	if tlsResolver != nil {
		draftTLS = tlsResolver
	} else {
		draftTLS = controlReferenceTLSPair{}
	}
	a.drafts, err = config.NewDraftService(config.DraftServiceConfig{
		DB: a.db, Validator: draftValidator, TLS: draftTLS, Keyring: keyring,
	})
	if err != nil {
		return err
	}
	a.effective, err = config.NewEffectiveService(config.EffectiveServiceConfig{
		DB: a.db, Keyring: keyring, Renderer: renderer,
		Desired: effectiveDesiredProvider{users: a.users, portable: a.controlMode},
	})
	if err != nil {
		return err
	}
	agentCA, err := control.LoadOrCreateCA(ctx, a.db, keyring, time.Now)
	if err != nil {
		return err
	}
	a.controlNodes, err = control.NewNodeService(a.db, time.Now)
	if err != nil {
		return err
	}
	a.enrollment, err = control.NewEnrollmentService(a.db, agentCA, masterKey, time.Now)
	if err != nil {
		return err
	}
	a.agentCommands, err = control.NewCommandService(a.db, keyring, a.logger, time.Now)
	if err != nil {
		return err
	}
	a.remote, err = control.NewRemoteService(control.RemoteConfig{
		DB: a.db, Nodes: a.controlNodes, Commands: a.agentCommands, Users: a.users,
		Renderer: renderer, Coordinator: a.coord,
		Dir: filepath.Join(a.cfg.DataDir, "remote"), Now: time.Now,
	})
	if err != nil {
		return err
	}
	if a.controlMode {
		a.configApplies, err = configapply.NewRemoteService(a.db, a.effective, remoteEffectiveDispatcher{remote: a.remote})
		if err != nil {
			return err
		}
	}
	a.resultWorker, err = control.NewResultWorker(a.db, a.agentCommands, time.Now)
	if err != nil {
		return err
	}
	if a.controlMode {
		a.trafficIngest, err = control.NewTrafficIngest(a.db, a.trafficDB, a.epochs, time.Now)
		if err != nil {
			return err
		}
		a.agentServer, err = control.NewAgentServer(control.AgentServerConfig{
			CertFile: a.cfg.AgentTLSCertFile, KeyFile: a.cfg.AgentTLSKeyFile,
			Enrollment: a.enrollment, Commands: a.agentCommands, Nodes: a.controlNodes,
			Traffic: a.trafficIngest, Audits: audits, Logger: a.logger, Now: time.Now,
		})
		if err != nil {
			return err
		}
	}
	subscriptionTokens, err := subscription.NewTokenService(a.db, masterKey, time.Now)
	if err != nil {
		return err
	}
	subscriptionConfigs, err := subscription.NewConfigStore(a.db)
	if err != nil {
		return err
	}
	a.subscriptions, err = subscription.NewService(subscription.ServiceConfig{
		Tokens: subscriptionTokens, Users: a.users, Configs: subscriptionConfigs,
		PublicBaseURL: a.cfg.PublicBaseURL,
	})
	if err != nil {
		return err
	}
	a.policy, err = policy.NewService(policy.ServiceConfig{
		Repo:      policy.NewRepository(a.db, time.Now),
		Cycles:    traffic.NewCycleService(a.trafficDB),
		Suspender: userSuspender{users: a.userSvc}, Audits: audits, Logger: a.logger,
	})
	if err != nil {
		return err
	}
	if !a.controlMode && a.adapter != nil && a.checkpoint != nil {
		a.worker, err = user.NewOperationWorker(user.WorkerConfig{
			DB: a.db, Repo: a.users, Coordinator: a.coord, Gate: a.deployRepo,
			Checkpointer: a.checkpoint,
			Adapter:      a.adapter, Controller: a.controller, ZeroSeeder: a.trafficDB, Logger: a.logger,
		})
		if err != nil {
			return err
		}
		a.reconciler, err = user.NewReconciler(user.ReconcilerConfig{
			DB: a.db, Repo: a.users, Coordinator: a.coord, Gate: a.deployRepo,
			Checkpointer: a.checkpoint, Adapter: a.adapter, Logger: a.logger,
		})
		if err != nil {
			return err
		}
		a.collector, err = traffic.NewCollector(traffic.CollectorConfig{
			DB: a.db, Repo: a.trafficDB, Epochs: a.epochs, Counters: a.adapter,
			Probe: identity, Logger: a.logger,
		})
		if err != nil {
			return err
		}
		checker, err := health.NewChecker(health.CheckerConfig{
			Controller: a.controller, Version: versionProbe, AllowedVersions: xray.SupportedCoreVersions,
			Users: a.adapter, Stats: a.adapter,
			Listeners: &health.ProcListenerInspector{},
			Canary:    health.NewTLSCanary(health.DefaultCanaryTimeout, a.deps.HealthServerName, a.deps.HealthRootCAs),
			Logger:    a.logger,
		})
		if err != nil {
			return err
		}
		a.configApplies, err = configapply.NewService(configapply.ServiceConfig{
			DB: a.db, Effective: a.effective,
			Validator: configapply.FileValidator{Validator: validator, Dir: filepath.Join(a.cfg.DataDir, "config", "candidates")},
			Writer:    configapply.StoreWriter{Store: a.store}, Controller: a.controller,
			Health: configapply.LayeredHealth{Checker: checker},
		})
		if err != nil {
			return err
		}
		a.deployments, err = deployment.NewService(deployment.ServiceConfig{
			DB: a.db, Store: a.store, Renderer: renderer, Validator: validator,
			Coordinator: a.coord, Users: a.users, Reconciler: a.reconciler,
			Health: checker, Controller: a.controller, Identity: identity, Epochs: a.epochs,
			Audits: audits, Logger: a.logger,
		})
		if err != nil {
			return err
		}
	}

	a.sessions, err = auth.NewSessionManager(a.db, auth.SessionConfig{TTL: auth.DefaultSessionTTL, Secure: true})
	if err != nil {
		return err
	}
	admins, err := auth.NewAdminRepository(a.db, secret.NewHasher())
	if err != nil {
		return err
	}
	var base api.ReadinessProvider
	if a.adapter != nil && versionProbe != nil {
		base = &api.ComponentReadiness{
			Controller: a.controller, Version: versionProbe, Stats: a.adapter,
			AllowedVersions: xray.SupportedCoreVersions,
		}
	}
	gate := &ReadinessGate{State: a.state, Ping: a.db.PingContext, Base: base, IgnoreCore: a.controlMode}
	a.webhooks, err = monitoring.NewWebhookStore(a.db, keyring)
	if err != nil {
		return err
	}
	deliveryQueue := monitoring.NewDeliveryQueue(a.db)
	a.monitor, err = monitoring.NewService(monitoring.ServiceConfig{
		DB: a.db, Webhooks: a.webhooks, Deliveries: deliveryQueue, Audits: audits, Logger: a.logger,
	})
	if err != nil {
		return err
	}
	a.delivery, err = monitoring.NewDeliveryWorker(a.db, a.webhooks, monitoring.NewHTTPSender(), a.logger)
	if err != nil {
		return err
	}
	source := &monitoring.RuntimeSource{
		Process: a.controller, Readiness: gate, Deployments: a.deployRepo, Traffic: a.trafficDB,
		Workers: func() []monitoring.WorkerHealth {
			if a.supervisor == nil {
				return nil
			}
			snapshot := a.supervisor.Snapshot()
			out := make([]monitoring.WorkerHealth, 0, len(snapshot))
			for _, worker := range snapshot {
				out = append(out, monitoring.WorkerHealth{
					Name: worker.Name, Running: worker.Running, Healthy: worker.Healthy,
					LastError: worker.LastError,
				})
			}
			return out
		},
	}
	if a.nodeID != "" {
		a.monitorWorker, err = monitoring.NewCollector(a.monitor, source, a.nodeID, a.logger)
		if err != nil {
			return err
		}
	}
	var versionReader operations.VersionProbe
	if versionProbe != nil {
		versionReader = versionProbe
	}
	var statsReader core.TrafficCounterReader
	if a.adapter != nil {
		statsReader = a.adapter
	}
	var reconciler operations.Reconciler
	if a.reconciler != nil {
		reconciler = a.reconciler
	}
	workerSnapshot := func() []operations.WorkerState {
		if a.supervisor == nil {
			return nil
		}
		snapshot := a.supervisor.Snapshot()
		out := make([]operations.WorkerState, 0, len(snapshot))
		for _, worker := range snapshot {
			out = append(out, operations.WorkerState{
				Name: worker.Name, Running: worker.Running, Healthy: worker.Healthy,
				Restarts: worker.Restarts, LastExit: worker.LastExit, LastError: worker.LastError,
			})
		}
		return out
	}
	var operatorActions api.OperatorActions
	var systemStatus api.SystemStatusProvider
	if a.controlMode {
		operatorActions = unavailableOperatorActions{}
		systemStatus = &controlSystemStatus{DB: a.db, Nodes: a.controlNodes,
			Traffic: a.trafficDB, WorkerSnapshot: workerSnapshot}
	} else {
		a.operations, err = operations.NewService(operations.ServiceConfig{
			DB: a.db, NodeID: a.nodeID, Coordinator: a.coord, Gate: a.deployRepo,
			Deployments: a.deployRepo, Controller: a.controller, Version: versionReader,
			Stats: statsReader, Identity: identity, Traffic: a.trafficDB,
			Reconciler: reconciler, Retrier: a.userSvc, Readiness: gate,
			AllowedVersions: xray.SupportedCoreVersions,
			Workers:         workerSnapshot,
			Audits:          audits, Logger: a.logger,
		})
		if err != nil {
			return err
		}
		operatorActions = a.operations
		systemStatus = a.operations
	}
	var deployer api.Deployer = unavailableDeployer{}
	var rollbacker api.Rollbacker = unavailableRollbacker{}
	if a.deployments != nil {
		deployer = a.deployments
		rollbacker = a.deployments
	}
	engine, err := api.NewRouter(api.RouterConfig{
		DB:    a.db,
		Users: a.userSvc, UserQuery: a.users, Traffic: a.trafficDB, Store: a.store,
		Nodes: nodes.NewRepository(a.db), NodeMutations: nodes.NewRepository(a.db),
		Subscriptions: a.subscriptions, Policies: a.policy,
		Monitor: a.monitor, Webhooks: a.webhooks, Diagnostics: a.diagnostics,
		ControlNodes: a.controlNodes, ControlEnrollment: a.enrollment, Commands: a.agentCommands,
		Remote:   a.remote,
		Deployer: deployer, Rollbacker: rollbacker, DeploymentQuery: a.deployRepo,
		Inbounds: a.inbounds, InboundQuery: inbound.NewRepository(a.db), Drafts: a.drafts,
		EffectiveConfig: a.effective, ConfigApplies: a.configApplies,
		Operations: operatorActions, System: systemStatus,
		Admins: admins, Sessions: a.sessions, Limiter: auth.NewLoginLimiter(auth.DefaultLoginLimit, auth.DefaultLoginWindow),
		Readiness: gate, AgentRuntime: a.agentRuntimeReadiness(), ControlMode: a.controlMode,
		ManagementNodeID: a.cfg.ManagementNodeID,
		Audits:           audits, Logger: a.logger,
	})
	if err != nil {
		return err
	}
	a.engine = engine
	a.supervisor = a.buildSupervisor()
	return nil
}

type effectiveDesiredProvider struct {
	users    *user.Repository
	portable bool
}

func (p effectiveDesiredProvider) Desired(ctx context.Context, nodeID string) (config.DesiredState, error) {
	snapshot, err := p.users.SnapshotDesired(ctx, nodeID)
	if err != nil {
		return config.DesiredState{}, err
	}
	snapshot.Config.Portable = p.portable
	return config.DesiredState{Generation: snapshot.Generation, Config: snapshot.Config}, nil
}

type remoteEffectiveDispatcher struct{ remote *control.RemoteService }

func (d remoteEffectiveDispatcher) DispatchEffective(ctx context.Context, nodeID, operationID string, prepared *config.PreparedDocument, expected string) error {
	_, err := d.remote.ApplyEffective(ctx, nodeID, operationID, prepared, expected)
	return err
}

// unavailableDeployer keeps the management API composed while the deployment
// service cannot exist (missing Xray binary/validator). A deploy attempt gets
// a truthful unavailable error; nothing is written.
type unavailableDeployer struct{}

func (unavailableDeployer) Publish(context.Context, deployment.Request) (*deployment.Deployment, error) {
	return nil, core.NewError(core.ErrUnavailable, "bootstrap.unavailableDeployer",
		"the deployment service is not available: the Xray binary is not configured")
}

// unavailableRollbacker keeps the management API composed while the
// deployment service cannot exist. A rollback request gets a truthful
// unavailable error; nothing is written.
type unavailableRollbacker struct{}

func (unavailableRollbacker) Rollback(context.Context, deployment.RollbackRequest) (*deployment.Deployment, error) {
	return nil, core.NewError(core.ErrUnavailable, "bootstrap.unavailableRollbacker",
		"the rollback service is not available: the Xray binary is not configured")
}

// buildSupervisor composes the supervised workers. The session cleaner always
// exists; core-dependent loops are added only when their services exist.
func (a *App) buildSupervisor() *Supervisor {
	workers := []Worker{{
		Name: "session_cleanup",
		Run: func(ctx context.Context) error {
			return every(ctx, sessionCleanupInterval, func(ctx context.Context) {
				if deleted, err := a.sessions.Cleanup(ctx); err != nil {
					a.logger.Warn("session cleanup failed", slog.String("error", err.Error()))
				} else if deleted > 0 {
					a.logger.Info("expired sessions removed", slog.Int64("count", deleted))
				}
			})
		},
	}}
	if a.trafficIngest != nil {
		workers = append(workers, Worker{
			Name: "traffic_batch_cleanup",
			Run: func(ctx context.Context) error {
				cleanup := func(ctx context.Context) {
					before := time.Now().Add(-trafficBatchRetention).UnixMilli()
					deleted, err := a.trafficIngest.CleanupAppliedBefore(ctx, before, 1000)
					if err != nil {
						a.logger.Warn("traffic batch cleanup failed", slog.String("error", err.Error()))
						return
					}
					if deleted > 0 {
						a.logger.Info("expired traffic batches removed", slog.Int64("count", deleted))
					}
				}
				cleanup(ctx)
				return every(ctx, trafficBatchCleanupInterval, cleanup)
			},
		})
	}
	if a.identity != nil && a.epochs != nil && a.nodeID != "" {
		workers = append(workers, Worker{
			Name: "core_monitor",
			Run: func(ctx context.Context) error {
				return every(ctx, coreMonitorInterval, func(ctx context.Context) {
					identity, err := a.identity.Probe(ctx)
					if err != nil || identity.PID == 0 {
						a.state.SetCoreKnown(false)
						return
					}
					if _, err := a.epochs.Observe(ctx, a.nodeID, identity, false, false); err != nil {
						a.state.SetCoreKnown(false)
						return
					}
					a.state.SetCoreKnown(true)
				})
			},
		})
	}
	if a.policy != nil {
		workers = append(workers, Worker{
			Name: "policy_evaluation",
			Run: func(ctx context.Context) error {
				return every(ctx, policyLoopInterval, func(ctx context.Context) {
					report, err := a.policy.RunOnce(ctx)
					if err != nil {
						a.logger.Warn("policy evaluation error", slog.String("error", err.Error()))
						return
					}
					if report.Suspended > 0 || report.SkippedGap > 0 || report.Failed > 0 {
						a.logger.Info("policy evaluation completed",
							slog.Int("suspended", report.Suspended),
							slog.Int("skipped_gap", report.SkippedGap),
							slog.Int("failed", report.Failed))
					}
				})
			},
		})
	}
	if a.monitorWorker != nil {
		workers = append(workers, Worker{
			Name: "monitor_collection",
			Run: func(ctx context.Context) error {
				if err := a.monitorWorker.CollectOnce(ctx); err != nil {
					a.logger.Warn("monitor collection error", slog.String("error", err.Error()))
				}
				return every(ctx, monitorLoopInterval, func(ctx context.Context) {
					if err := a.monitorWorker.CollectOnce(ctx); err != nil {
						a.logger.Warn("monitor collection error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.delivery != nil {
		workers = append(workers, Worker{
			Name: "webhook_delivery",
			Run: func(ctx context.Context) error {
				return every(ctx, monitorLoopInterval, func(ctx context.Context) {
					if err := a.delivery.RunOnce(ctx); err != nil {
						a.logger.Warn("webhook delivery error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.resultWorker != nil {
		workers = append(workers, Worker{
			Name: "remote_result_worker",
			Run: func(ctx context.Context) error {
				return every(ctx, remoteControlLoopInterval, func(ctx context.Context) {
					if err := a.resultWorker.RunOnce(ctx); err != nil {
						a.logger.Warn("remote result worker error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.controlMode && a.remote != nil {
		workers = append(workers, Worker{
			Name: "remote_user_sync",
			Run: func(ctx context.Context) error {
				return every(ctx, remoteControlLoopInterval, func(ctx context.Context) {
					if err := a.remote.SyncUsersOnce(ctx); err != nil {
						a.logger.Warn("remote user sync error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.controlMode && a.monitor != nil && a.controlNodes != nil {
		workers = append(workers, Worker{
			Name: "agent_monitor",
			Run: func(ctx context.Context) error {
				return every(ctx, monitorLoopInterval, func(ctx context.Context) {
					a.collectAgentSignals(ctx)
				})
			},
		})
	}
	if a.controlMode && a.controlNodes != nil {
		workers = append(workers, Worker{
			Name: "agent_liveness",
			Run: func(ctx context.Context) error {
				return every(ctx, reconcileLoopInterval, func(ctx context.Context) {
					if changed, err := a.controlNodes.MarkOffline(ctx, 90*time.Second); err != nil {
						a.logger.Warn("agent liveness update failed", slog.String("error", err.Error()))
					} else if changed > 0 {
						a.logger.Info("nodes marked offline", slog.Int64("count", changed))
					}
				})
			},
		})
	}
	if a.worker != nil {
		workers = append(workers, Worker{
			Name: "operation_worker",
			Run: func(ctx context.Context) error {
				return every(ctx, operationLoopInterval, func(ctx context.Context) {
					if _, err := a.worker.RunOnce(ctx); err != nil {
						a.logger.Warn("operation worker error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.reconciler != nil && a.nodeID != "" {
		workers = append(workers, Worker{
			Name: "reconciler",
			Run: func(ctx context.Context) error {
				return every(ctx, reconcileLoopInterval, func(ctx context.Context) {
					if _, err := a.reconciler.ReconcileNode(ctx, a.nodeID); err != nil {
						a.logger.Warn("reconciler error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	if a.collector != nil && a.nodeID != "" {
		scheduler, err := traffic.NewScheduler(traffic.SchedulerConfig{
			Sampler: a.collector, NodeID: a.nodeID, Interval: 5 * time.Second, Logger: a.logger,
		})
		if err == nil {
			workers = append(workers, Worker{Name: "traffic_collector", Run: scheduler.Run})
		}
	}
	if a.deployments != nil && a.nodeID != "" {
		workers = append(workers, Worker{
			Name: "deployment_recovery",
			Run: func(ctx context.Context) error {
				return every(ctx, recoveryLoopInterval, func(ctx context.Context) {
					if _, err := a.deployments.Recover(ctx, a.nodeID); err != nil {
						a.logger.Warn("deployment recovery error", slog.String("error", err.Error()))
					}
				})
			},
		})
	}
	supervisor, err := NewSupervisor(SupervisorConfig{Workers: workers, State: a.state, Logger: a.logger})
	if err != nil {
		// Session cleanup alone is always valid; this is unreachable in
		// practice but keeps the constructor total.
		panic(err)
	}
	return supervisor
}

// every runs fn on a ticker until the context is cancelled. A failure inside
// fn must be handled by fn; the loop itself only stops on cancellation.
func every(ctx context.Context, interval time.Duration, fn func(context.Context)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			fn(ctx)
		}
	}
}

// recoverDeploymentsStep resumes or terminates nonterminal deployments.
func (a *App) recoverDeploymentsStep(ctx context.Context) error {
	if a.deployments == nil || a.nodeID == "" {
		return errors.New("deployment recovery is unavailable")
	}
	_, err := a.deployments.Recover(ctx, a.nodeID)
	return err
}

// observeCoreStep observes the process identity and opens the traffic epoch.
func (a *App) observeCoreStep(ctx context.Context) error {
	if a.identity == nil || a.epochs == nil || a.nodeID == "" {
		return errors.New("core observation is unavailable")
	}
	identity, err := a.identity.Probe(ctx)
	if err != nil {
		return err
	}
	if identity.PID == 0 {
		return errors.New("the core process is not running")
	}
	_, err = a.epochs.Observe(ctx, a.nodeID, identity, false, false)
	return err
}

// checkpointStep renders and publishes the recovery checkpoint of the current
// desired generation under a short lease.
func (a *App) checkpointStep(ctx context.Context) error {
	if a.checkpoint == nil || a.users == nil || a.nodeID == "" {
		return errors.New("recovery checkpoint is unavailable")
	}
	snapshot, err := a.users.SnapshotDesired(ctx, a.nodeID)
	if err != nil {
		return err
	}
	lease, err := a.coord.Acquire(ctx, a.nodeID, coordination.OwnerCheckpoint, "startup-checkpoint", time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = lease.Release(context.Background()) }()
	// A DEGRADED node has unknown active content. The startup checkpoint must
	// not overwrite the runtime file (or its evidence) before a human has
	// resolved the node; recovery readiness stays false and the read-only
	// management surface remains available.
	if err := a.deployRepo.AssertNodeMutable(ctx, a.nodeID); err != nil {
		return err
	}
	_, err = a.checkpoint.Checkpoint(ctx, lease, config.DesiredSnapshot{
		NodeID: a.nodeID, Generation: snapshot.Generation, Config: snapshot.Config,
	})
	return err
}

// reconcileUsersStep reconciles the desired users into the runtime.
func (a *App) reconcileUsersStep(ctx context.Context) error {
	if a.reconciler == nil || a.nodeID == "" {
		return errors.New("user reconciliation is unavailable")
	}
	_, err := a.reconciler.ReconcileNode(ctx, a.nodeID)
	return err
}

// startHTTP opens the management listener. It is the last startup step and
// must bind loopback only.
func (a *App) startHTTP() error {
	listener, err := net.Listen("tcp", a.cfg.HTTPListen)
	if err != nil {
		return fmt.Errorf("bootstrap: listen on %s: %w", a.cfg.HTTPListen, err)
	}
	a.listener = listener
	a.httpServer = &http.Server{
		Handler:           a.engine,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if serveErr := a.httpServer.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			a.logger.Error("management listener stopped", slog.String("error", serveErr.Error()))
		}
	}()
	a.logger.Info("management API listening", slog.String("address", listener.Addr().String()))
	if a.agentServer != nil {
		agentListener, err := tls.Listen("tcp", a.cfg.AgentListen, a.agentServer.TLSConfig())
		if err != nil {
			return fmt.Errorf("bootstrap: listen for Agents on %s: %w", a.cfg.AgentListen, err)
		}
		a.agentListener = agentListener
		a.agentHTTP = &http.Server{
			Handler:           a.agentServer.Handler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      45 * time.Second,
			IdleTimeout:       90 * time.Second,
		}
		go func() {
			if serveErr := a.agentHTTP.Serve(agentListener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				a.logger.Error("Agent listener stopped", slog.String("error", serveErr.Error()))
			}
		}()
		a.logger.Info("Agent mTLS listener started", slog.String("address", agentListener.Addr().String()))
	}
	return nil
}

// shutdown follows the architecture order: stop accepting mutations, stop the
// workers, attempt a final traffic sample, close gRPC and SQLite. Xray is
// never stopped.
func (a *App) shutdown(ctx context.Context) error {
	a.cleanup(ctx)
	return nil
}

func (a *App) cleanup(ctx context.Context) {
	hooks := shutdownHooks{
		CloseAdapter: func() {
			if a.adapter != nil {
				_ = a.adapter.Close()
			}
		},
		CloseDB: func() {
			if a.db != nil {
				_ = a.db.Close()
			}
		},
	}
	if a.httpServer != nil {
		hooks.StopHTTP = a.httpServer.Shutdown
	}
	if a.agentHTTP != nil {
		// Agent polling and uploads are retryable and idempotent. A graceful
		// HTTP shutdown would wait for an active long poll until the entire
		// process deadline expires, leaving no time for workers or SQLite.
		hooks.StopAgentHTTP = func(context.Context) error { return a.agentHTTP.Close() }
	}
	if a.supervisor != nil {
		hooks.StopWorkers = a.supervisor.Stop
	}
	if a.collector != nil && a.nodeID != "" {
		hooks.FinalSample = func(ctx context.Context) error { return a.collector.Sample(ctx, a.nodeID) }
	}
	if a.epochs != nil && a.nodeID != "" {
		hooks.CloseOrderly = func(ctx context.Context) error { return a.epochs.CloseOrderly(ctx, a.nodeID) }
	}
	runShutdown(ctx, hooks, a.logger)
}

// singleNodeID returns the node id of a single-node deployment, or an empty
// string when zero or multiple nodes exist (multi-node is out of Phase 1).
func singleNodeID(ctx context.Context, db *sql.DB) string {
	rows, err := db.QueryContext(ctx, `SELECT id FROM nodes LIMIT 2`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return ""
		}
		ids = append(ids, id)
	}
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// userSuspender adapts the existing user service to the narrow policy
// capability. Policy never reaches into Xray or reimplements lifecycle rules.
type userSuspender struct {
	users *user.Service
}

// Suspend delegates to the user service and discards the operation details;
// the operation rows remain the durable record.
func (s userSuspender) Suspend(ctx context.Context, userID string) error {
	_, err := s.users.Suspend(ctx, userID)
	return err
}

// xrayStatsProbe adapts the Xray adapter to the fixed diagnostic probe.
type xrayStatsProbe struct {
	adapter *xray.Adapter
}

// Probe reads the user counters through the fixed loopback client.
func (p xrayStatsProbe) Probe(ctx context.Context) error {
	if p.adapter == nil {
		return core.NewError(core.ErrUnavailable, "bootstrap.xrayStatsProbe", "the adapter is unavailable")
	}
	_, err := p.adapter.ReadUserCounters(ctx)
	return err
}

// unavailableOperatorActions keeps the v1 recovery routes composed in control
// mode without a local Xray write path. The v2 node-scoped API is the remote
// interface.
type unavailableOperatorActions struct{}

func (unavailableOperatorActions) Restart(context.Context, string) (*operations.RestartResult, error) {
	return nil, core.NewError(core.ErrUnavailable, "bootstrap.unavailableOperatorActions",
		"local core actions are unavailable in control mode")
}

func (unavailableOperatorActions) Reconcile(context.Context, string) (*user.ReconcileReport, error) {
	return nil, core.NewError(core.ErrUnavailable, "bootstrap.unavailableOperatorActions",
		"local reconciliation is unavailable in control mode")
}

func (unavailableOperatorActions) RetryOperation(context.Context, string) (*user.Operation, error) {
	return nil, core.NewError(core.ErrUnavailable, "bootstrap.unavailableOperatorActions",
		"local operation retry is unavailable in control mode")
}

// controlSystemStatus reports the truthful control-side state without
// pretending a local core exists. Node health is reported by /api/v2/nodes.
type controlSystemStatus struct {
	DB             *sql.DB
	Nodes          *control.NodeService
	Traffic        *traffic.Repository
	WorkerSnapshot func() []operations.WorkerState
	now            func() time.Time
	observeHost    func(context.Context) operations.HostState
	hostMu         sync.Mutex
	host           operations.HostState
	hostCachedAt   time.Time
}

const controlHostCacheTTL = 5 * time.Second

func (s *controlSystemStatus) cachedHost(ctx context.Context) operations.HostState {
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	current := now()
	if !s.hostCachedAt.IsZero() && current.Sub(s.hostCachedAt) <= controlHostCacheTTL {
		return s.host
	}
	observe := operations.ObserveHost
	if s.observeHost != nil {
		observe = s.observeHost
	}
	s.host = observe(ctx)
	s.hostCachedAt = current
	return s.host
}

func (s *controlSystemStatus) Status(ctx context.Context) (*operations.SystemStatus, error) {
	status := &operations.SystemStatus{
		Host: s.cachedHost(ctx),
		Readiness: operations.ReadyState{Ready: false,
			Reason: "control mode: node runtime health is reported by /api/v2/nodes"},
		Database: operations.DatabaseState{Available: s.DB.PingContext(ctx) == nil},
		Core: operations.CoreState{Running: false, VersionVerified: false,
			VersionReason: "control mode has no local core"},
		Workers: s.workers(),
	}
	_ = s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&status.Database.SchemaVersion)
	if s.Nodes != nil {
		nodes, err := s.Nodes.List(ctx)
		if err != nil {
			return nil, err
		}
		if len(nodes) == 1 {
			status.NodeID = nodes[0].ID
			status.DesiredGeneration = nodes[0].DesiredGeneration
			status.ObservedGeneration = nodes[0].ObservedGeneration
		}
	}
	return status, nil
}

func (s *controlSystemStatus) Workers(context.Context) ([]operations.WorkerState, error) {
	return s.workers(), nil
}

func (s *controlSystemStatus) workers() []operations.WorkerState {
	if s.WorkerSnapshot == nil {
		return nil
	}
	return s.WorkerSnapshot()
}

// controlReferenceTLSPair rejects raw TLS paths in control mode; draft
// validation is therefore semantic/pinned only and the Agent performs the
// final controlled-reference and key-pair check.
type controlReferenceTLSPair struct{}

func (controlReferenceTLSPair) ValidatePair(string, string) error {
	return core.NewError(core.ErrInvalidArgument, "bootstrap.controlReferenceTLSPair",
		"raw TLS paths are not available on the Control server; use controlled TLS references")
}

// agentRuntimeReadiness reports a fresh online Agent for a node. It is used
// by the v1 compatibility read layer in control mode to avoid claiming a
// stored IN_SYNC value while the node's runtime is unobservable.
type agentRuntimeReadiness struct {
	nodes *control.NodeService
	now   func() time.Time
}

func (a *App) agentRuntimeReadiness() api.AgentRuntimeReadiness {
	if !a.controlMode || a.controlNodes == nil {
		return nil
	}
	return &agentRuntimeReadiness{nodes: a.controlNodes, now: time.Now}
}

func (r *agentRuntimeReadiness) Ready(ctx context.Context, nodeID string) (bool, string) {
	node, err := r.nodes.Find(ctx, nodeID)
	if err != nil {
		return false, "the node does not exist"
	}
	if !node.AgentManaged {
		return false, "the node is not Agent managed"
	}
	if node.AgentStatus != "ONLINE" {
		return false, "the Agent is not online"
	}
	if node.LastSeenAtMs == nil || r.now().Add(-90*time.Second).UnixMilli() > *node.LastSeenAtMs {
		return false, "the Agent heartbeat is stale"
	}
	return true, ""
}

// collectAgentSignals turns Agent heartbeat state into deduplicated monitor
// events. It never treats the Control HTTP listener as node health.
func (a *App) collectAgentSignals(ctx context.Context) {
	if a.monitor == nil || a.controlNodes == nil {
		return
	}
	nodes, err := a.controlNodes.List(ctx)
	if err != nil {
		return
	}
	for _, node := range nodes {
		if !node.AgentManaged {
			continue
		}
		var signals []monitoring.Signal
		stale := node.LastSeenAtMs == nil || time.Now().Add(-90*time.Second).UnixMilli() > *node.LastSeenAtMs
		switch {
		case node.AgentStatus == "REVOKED":
			signals = append(signals, monitoring.Signal{
				Fingerprint: "agent:" + node.ID + ":heartbeat", Kind: "AGENT",
				Severity: monitoring.SeverityWarning, Title: "Agent certificate is revoked",
				NodeID: node.ID, ResourceType: "node", ResourceID: node.ID,
				Details: map[string]any{"node_name": node.Name, "agent_status": node.AgentStatus},
			})
		case node.AgentStatus != "ONLINE" || stale:
			signals = append(signals, monitoring.Signal{
				Fingerprint: "agent:" + node.ID + ":heartbeat", Kind: "AGENT",
				Severity: monitoring.SeverityCritical, Title: "Agent heartbeat is stale or offline",
				NodeID: node.ID, ResourceType: "node", ResourceID: node.ID,
				Details: map[string]any{"node_name": node.Name, "agent_status": node.AgentStatus, "stale": stale},
			})
		}
		if err := a.monitor.Reconcile(ctx, "AGENT", node.ID, signals); err != nil {
			a.logger.Warn("agent monitor reconcile failed", slog.String("node_id", node.ID))
		}
		if a.trafficDB == nil {
			continue
		}
		_, recent, err := a.trafficDB.GapCounts(ctx, node.ID, time.Now().Add(-24*time.Hour).UnixMilli())
		if err != nil {
			a.logger.Warn("traffic gap query failed", slog.String("node_id", node.ID))
			continue
		}
		var gaps []monitoring.Signal
		if recent > 0 {
			gaps = append(gaps, monitoring.Signal{Fingerprint: "agent-traffic:" + node.ID, Kind: "TRAFFIC_GAP", Severity: monitoring.SeverityWarning,
				Title: "Traffic records incomplete in the last 24 hours", NodeID: node.ID, ResourceType: "node", ResourceID: node.ID,
				Details: map[string]any{"recent_gaps": recent, "node_name": node.Name}})
		}
		if err := a.monitor.Reconcile(ctx, "TRAFFIC_GAP", node.ID, gaps); err != nil {
			a.logger.Warn("traffic monitor reconcile failed", slog.String("node_id", node.ID))
		}

	}
}
