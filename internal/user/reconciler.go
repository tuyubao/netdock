package user

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// Reconciler computes the difference between the desired state, the recovery
// checkpoint and the observed runtime, and queues corrective operations.
//
// The rules follow ARCHITECTURE_DESIGN.md section 6.7:
//
//   - the checkpoint runs first, so the recovery configuration matches the
//     desired state before any difference is computed;
//   - the runtime list must be authoritative: a partial view produces no
//     operations at all;
//   - desired - observed becomes ADD operations;
//   - observed - desired becomes REMOVE operations only for managed nd:
//     users that carry a desired-present=0 credential row; managed keys
//     without any row and foreign keys produce drift warnings, never
//     removals;
//   - an observable mismatch (protocol) on a desired key becomes a REPLACE;
//   - credential content is not observable through the current API, so the
//     report says UNVERIFIABLE and never claims content consistency.
type Reconciler struct {
	db           *sql.DB
	repo         *Repository
	coord        *coordination.Coordinator
	gate         MutationGate
	checkpointer *config.Checkpointer
	adapter      core.RuntimeUserManager
	logger       *slog.Logger
}

// ReconcilerConfig configures a Reconciler.
type ReconcilerConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Repo is the repository.
	Repo *Repository
	// Coordinator is the node mutation coordinator.
	Coordinator *coordination.Coordinator
	// Gate refuses reconciliation side effects while the latest deployment
	// is DEGRADED. It is required.
	Gate MutationGate
	// Checkpointer publishes the recovery checkpoint.
	Checkpointer *config.Checkpointer
	// Adapter observes the runtime.
	Adapter core.RuntimeUserManager
	// Logger receives operation events without credential material.
	Logger *slog.Logger
}

// reconcileLeaseTTL bounds one reconciliation pass.
const reconcileLeaseTTL = 60 * time.Second

// NewReconciler returns a Reconciler.
func NewReconciler(cfg ReconcilerConfig) (*Reconciler, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "database is required")
	}
	if cfg.Repo == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "repository is required")
	}
	if cfg.Coordinator == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "coordinator is required")
	}
	if cfg.Gate == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "deployment mutation gate is required")
	}
	if cfg.Checkpointer == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "checkpointer is required")
	}
	if cfg.Adapter == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewReconciler", "adapter is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Reconciler{
		db: cfg.DB, repo: cfg.Repo, coord: cfg.Coordinator, gate: cfg.Gate,
		checkpointer: cfg.Checkpointer, adapter: cfg.Adapter, logger: logger,
	}, nil
}

// ReconcileNode runs one reconciliation pass for a node. It acquires and
// releases the node mutation lease itself.
func (r *Reconciler) ReconcileNode(ctx context.Context, nodeID string) (*ReconcileReport, error) {
	const op = "user.Reconciler.ReconcileNode"
	if strings.TrimSpace(nodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}

	lease, err := r.coord.Acquire(ctx, nodeID, coordination.OwnerReconcile, "reconcile-"+ulid.Make().String(), reconcileLeaseTTL)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := lease.Release(context.Background()); err != nil {
			r.logger.Debug("reconcile lease release failed", slog.String("class", errorClassName(err)))
		}
	}()
	return r.reconcileWithLease(ctx, nodeID, lease)
}

// ReconcileNodeUnderLease runs one reconciliation pass with a lease the
// caller already holds. The deployment service uses it: it owns the node
// mutation lease for its whole lifetime, so the reconciliation must not try
// to acquire a second, conflicting lease.
func (r *Reconciler) ReconcileNodeUnderLease(ctx context.Context, nodeID string, lease *coordination.Lease) (*ReconcileReport, error) {
	const op = "user.Reconciler.ReconcileNodeUnderLease"
	if strings.TrimSpace(nodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	if lease == nil || lease.NodeID != nodeID {
		return nil, core.NewError(core.ErrInvalidArgument, op, "a matching node mutation lease is required")
	}
	return r.reconcileWithLease(ctx, nodeID, lease)
}

func (r *Reconciler) reconcileWithLease(ctx context.Context, nodeID string, lease *coordination.Lease) (*ReconcileReport, error) {
	if err := r.gate.AssertNodeMutable(ctx, nodeID); err != nil {
		return nil, err
	}

	// The checkpoint precedes the diffing: the recovery configuration must
	// carry the desired state before any corrective operation exists.
	snapshot, err := r.repo.SnapshotDesired(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if _, err := r.checkpointer.Checkpoint(ctx, lease, config.DesiredSnapshot{
		NodeID: nodeID, Generation: snapshot.Generation, Config: snapshot.Config,
	}); err != nil {
		r.logger.Warn("reconcile checkpoint failed",
			slog.String("node_id", nodeID),
			slog.String("error_class", errorClassName(err)))
		return nil, err
	}

	report := &ReconcileReport{
		NodeID:                 nodeID,
		Generation:             snapshot.Generation,
		Complete:               true,
		CredentialVerification: string(VerifiedUnverifiable),
	}

	// Observed state, per inbound tag. A failure makes the whole pass
	// authoritative-less: no operations are created.
	observed := map[string][]core.RuntimeUser{}
	for _, inbound := range snapshot.Config.Inbounds {
		users, err := r.adapter.ListRuntimeUsers(ctx, inbound.Tag)
		if err != nil {
			r.logger.Warn("reconcile observation failed",
				slog.String("node_id", nodeID),
				slog.String("inbound_tag", inbound.Tag),
				slog.String("error_class", errorClassName(err)))
			return report, err
		}
		observed[inbound.Tag] = users
	}

	if err := r.computeCorrections(ctx, lease, snapshot, observed, report); err != nil {
		return nil, err
	}

	r.logger.Info("reconcile pass finished",
		slog.String("node_id", nodeID),
		slog.Int64("generation", snapshot.Generation),
		slog.Int("created_operations", len(report.Created)),
		slog.Int("drift_warnings", len(report.DriftWarnings)))
	return report, nil
}

// computeCorrections computes the difference and inserts the corrective
// operations in one fenced transaction.
func (r *Reconciler) computeCorrections(ctx context.Context, lease *coordination.Lease, snapshot *DesiredSnapshot, observed map[string][]core.RuntimeUser, report *ReconcileReport) error {
	var created []*Operation
	err := database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, snapshot.Generation); err != nil {
			return err
		}
		for _, inbound := range snapshot.Config.Inbounds {
			desiredKeys := map[string]*Credential{}
			for _, user := range inbound.Users {
				cred, err := r.repo.FindCredentialByRuntimeKey(ctx, user.RuntimeKey)
				if err != nil {
					return err
				}
				desiredKeys[user.RuntimeKey] = cred
			}
			observedKeys := map[string]*core.RuntimeUser{}
			for i := range observed[inbound.Tag] {
				user := observed[inbound.Tag][i]
				observedKeys[user.RuntimeKey] = &user
			}

			// desired - observed -> ADD.
			for key, cred := range desiredKeys {
				if _, ok := observedKeys[key]; ok {
					continue
				}
				op, err := r.correctiveOperationTx(ctx, tx, lease, snapshot, cred, OperationKindAdd)
				if err != nil {
					return err
				}
				if op != nil {
					created = append(created, op)
				}
			}
			// observed - desired -> REMOVE (managed orphans only) or REPLACE
			// (observable mismatch) or a drift warning.
			for key, runtimeUser := range observedKeys {
				cred, desired := desiredKeys[key]
				if desired {
					if cred.Protocol != runtimeUser.Protocol {
						op, err := r.correctiveOperationTx(ctx, tx, lease, snapshot, cred, OperationKindReplace)
						if err != nil {
							return err
						}
						if op != nil {
							created = append(created, op)
						}
					}
					continue
				}
				if !strings.HasPrefix(key, namespacePrefix) {
					report.DriftWarnings = append(report.DriftWarnings,
						"unmanaged user "+key+" on inbound "+inbound.Tag+" is not in the desired state and was left untouched")
					continue
				}
				managed, err := r.repo.FindCredentialByRuntimeKey(ctx, key)
				if errors.Is(err, core.ErrNotFound) {
					// A managed key with no desired record at all: removing
					// it cannot be recorded as an operation (the schema
					// requires a credential), so it is reported instead of
					// touched.
					report.DriftWarnings = append(report.DriftWarnings,
						"managed user "+key+" on inbound "+inbound.Tag+" has no desired record and was left untouched")
					continue
				}
				if err != nil {
					return err
				}
				if managed.DesiredPresent {
					continue // covered by the desired side
				}
				op, err := r.correctiveOperationTx(ctx, tx, lease, snapshot, managed, OperationKindRemove)
				if err != nil {
					return err
				}
				if op != nil {
					created = append(created, op)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	report.Created = created
	return nil
}

// correctiveOperationTx inserts one corrective operation unless an open
// operation for the same credential and kind already exists. The key is a
// ULID: the transaction is atomic, so a crash cannot leave partial inserts.
func (r *Reconciler) correctiveOperationTx(ctx context.Context, tx *sql.Tx, lease *coordination.Lease, snapshot *DesiredSnapshot, cred *Credential, kind OperationKind) (*Operation, error) {
	open, err := r.repo.openOperationsForCredentialTx(ctx, tx, cred.ID)
	if err != nil {
		return nil, err
	}
	for _, existing := range open {
		if existing.Kind == kind {
			return nil, nil
		}
	}
	op := &Operation{
		ID:               ulid.Make().String(),
		NodeID:           snapshot.NodeID,
		CredentialID:     cred.ID,
		RuntimeKey:       cred.RuntimeKey,
		Kind:             kind,
		TargetGeneration: snapshot.Generation,
		IdempotencyKey:   ulid.Make().String(),
	}
	if err := r.repo.insertOperationTx(ctx, tx, op); err != nil {
		return nil, err
	}
	return op, nil
}
