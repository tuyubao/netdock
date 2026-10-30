// Package coordination owns the persisted node mutation lease and the
// monotonic fencing token of NetDock.
//
// Every mutation of derived state — a desired-state write, a recovery
// checkpoint, a HandlerService user operation, a deployment — must hold the
// node lease and must re-verify it through Lease.AssertCurrent immediately
// before its final state transition. The fencing token is monotonic and never
// resets, so a worker whose lease expired and was taken over can no longer
// authorize anything: its renew, release, and every compare-and-swap fail on
// the old token.
//
// Scope of the guarantee: fencing protects NetDock's own derived state (SQLite
// rows, config files, runtime operations issued through the adapter). It does
// not and cannot revoke an external side effect that was already dispatched —
// for example an AlterInbound call that reached Xray before the lease was
// lost. Those operations must be idempotent and are reconciled from observed
// state; the fencing token only decides which writer is allowed to act next.
package coordination

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// OwnerKind identifies the kind of work that holds the lease. The set is
// fixed by the CHECK constraint of the reviewed node_mutation_leases schema.
type OwnerKind string

const (
	// OwnerDesiredWrite is a desired-state write (HTTP request path).
	OwnerDesiredWrite OwnerKind = "DESIRED_WRITE"
	// OwnerUserOperation is a runtime user operation worker.
	OwnerUserOperation OwnerKind = "USER_OPERATION"
	// OwnerCheckpoint is a recovery checkpoint worker.
	OwnerCheckpoint OwnerKind = "CHECKPOINT"
	// OwnerDeployment is a full configuration release.
	OwnerDeployment OwnerKind = "DEPLOYMENT"
	// OwnerReconcile is a startup or periodic reconciliation pass.
	OwnerReconcile OwnerKind = "RECONCILE"
)

func validOwnerKind(kind OwnerKind) bool {
	switch kind {
	case OwnerDesiredWrite, OwnerUserOperation, OwnerCheckpoint, OwnerDeployment, OwnerReconcile:
		return true
	}
	return false
}

// Coordination error classes. Callers distinguish outcomes with errors.Is.
var (
	// ErrInvalidArgument marks a rejected call: empty identifiers, an
	// unknown owner kind, a non-positive TTL, a nil transaction, or a
	// negative generation.
	ErrInvalidArgument = errors.New("coordination: invalid argument")
	// ErrNodeNotFound marks an operation on a node that does not exist.
	ErrNodeNotFound = errors.New("coordination: node not found")
	// ErrLeaseHeld marks an acquisition rejected because a live owner holds
	// the lease.
	ErrLeaseHeld = errors.New("coordination: lease held by another owner")
	// ErrLeaseExpired marks an operation on a lease whose TTL has passed.
	ErrLeaseExpired = errors.New("coordination: lease expired")
	// ErrLeaseLost marks an operation by a lease whose token is no longer
	// current: the lease was taken over or released. This is the fencing
	// failure a stale worker must treat as "stop immediately".
	ErrLeaseLost = errors.New("coordination: lease lost to another owner")
	// ErrGenerationChanged marks a side-effect CAS whose target desired
	// generation no longer matches the node.
	ErrGenerationChanged = errors.New("coordination: desired generation changed")
	// ErrBusy marks a SQLite busy or locked failure after the busy timeout.
	ErrBusy = errors.New("coordination: database busy")
	// ErrAbnormalState marks persisted state the coordinator did not expect.
	ErrAbnormalState = errors.New("coordination: unexpected persisted lease state")
)

// Error is a classified coordination error. Class is the sentinel callers
// match with errors.Is; Op and Detail add context without ever carrying a
// credential or a secret.
type Error struct {
	Class  error
	Op     string
	Detail string
}

func (e *Error) Error() string {
	switch {
	case e.Op == "":
		return e.Detail
	case e.Detail == "":
		return e.Class.Error() + ": " + e.Op
	default:
		return e.Class.Error() + ": " + e.Op + ": " + e.Detail
	}
}

func (e *Error) Unwrap() error { return e.Class }

func newError(class error, op, format string, args ...any) error {
	return &Error{Class: class, Op: op, Detail: fmt.Sprintf(format, args...)}
}

// Coordinator serializes node mutations through the persisted lease.
// It is safe for concurrent use; contention is resolved by SQLite write
// serialization plus the busy timeout.
type Coordinator struct {
	repo *leaseRepo
}

// NewCoordinator returns a coordinator backed by db, which must already be
// migrated and opened with the reviewed pragmas.
func NewCoordinator(db *sql.DB) *Coordinator {
	return &Coordinator{repo: &leaseRepo{db: db}}
}

// Acquire takes the node mutation lease for kind/ownerID with the given TTL.
// It succeeds when the row is free or held by an expired owner — the latter
// is a takeover and increments the fencing token. It fails with ErrLeaseHeld
// while a live owner holds the lease, with ErrNodeNotFound for an unknown
// node, and with ErrBusy when SQLite is locked beyond the busy timeout.
func (c *Coordinator) Acquire(ctx context.Context, nodeID string, kind OwnerKind, ownerID string, ttl time.Duration) (*Lease, error) {
	const op = "coordination.Acquire"
	if err := validateAcquire(nodeID, kind, ownerID, ttl); err != nil {
		return nil, newError(ErrInvalidArgument, op, "%v", err)
	}

	var lease *Lease
	err := c.repo.withLeaseTx(ctx, func(tx *sql.Tx) error {
		exists, err := c.repo.nodeExists(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if !exists {
			return newError(ErrNodeNotFound, op, "node %q does not exist", nodeID)
		}
		if err := c.repo.ensureRow(ctx, tx, nodeID); err != nil {
			return err
		}
		taken, err := c.repo.takeover(ctx, tx, nodeID, kind, ownerID, ttl)
		if err != nil {
			return err
		}
		if !taken {
			row, err := c.repo.read(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			return newError(ErrLeaseHeld, op, "held by %s/%s until %d",
				row.OwnerKind, row.OwnerID, row.ExpiresMs)
		}
		row, err := c.repo.read(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		lease = &Lease{
			NodeID:       row.NodeID,
			OwnerKind:    OwnerKind(row.OwnerKind),
			OwnerID:      row.OwnerID,
			FencingToken: row.Token,
			AcquiredAtMs: row.AcquiredMs,
			ExpiresAtMs:  row.ExpiresMs,
			coord:        c,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return lease, nil
}

func validateAcquire(nodeID string, kind OwnerKind, ownerID string, ttl time.Duration) error {
	if strings.TrimSpace(nodeID) == "" {
		return errors.New("node id is required")
	}
	if !validOwnerKind(kind) {
		return fmt.Errorf("owner kind %q is not allowed", kind)
	}
	if strings.TrimSpace(ownerID) == "" {
		return errors.New("owner id is required")
	}
	return validateTTL(ttl)
}

func validateTTL(ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("ttl must be positive")
	}
	// The schema requires lease_expires_at_ms > acquired_at_ms, so the TTL
	// must be at least one millisecond of database clock.
	if ttl.Milliseconds() < 1 {
		return errors.New("ttl must be at least 1ms")
	}
	return nil
}

// Lease is a held node mutation lease. Its FencingToken is monotonically
// increasing across owners and never resets. A Lease is only meaningful to
// its owner: after an expiry, a takeover, or a release, every method fails
// with ErrLeaseExpired or ErrLeaseLost and no persisted state is changed.
type Lease struct {
	// NodeID is the leased node.
	NodeID string
	// OwnerKind is the kind of work that holds the lease.
	OwnerKind OwnerKind
	// OwnerID identifies the concrete worker or request.
	OwnerID string
	// FencingToken is the monotonic token of this acquisition. Every later
	// acquisition on the node has a strictly higher token.
	FencingToken int64
	// AcquiredAtMs is the database clock at acquisition time, UTC Unix
	// milliseconds.
	AcquiredAtMs int64
	// ExpiresAtMs is the database clock at which the lease expires, UTC
	// Unix milliseconds.
	ExpiresAtMs int64

	coord *Coordinator
}

// Renew extends the lease to now+ttl, bounded by the TTL: an expired lease
// cannot be renewed (ErrLeaseExpired) and a lease taken over by another
// owner cannot be renewed (ErrLeaseLost).
func (l *Lease) Renew(ctx context.Context, ttl time.Duration) error {
	const op = "coordination.Lease.Renew"
	if err := validateTTL(ttl); err != nil {
		return newError(ErrInvalidArgument, op, "%v", err)
	}

	return l.coord.repo.withLeaseTx(ctx, func(tx *sql.Tx) error {
		renewed, err := l.coord.repo.renew(ctx, tx, l.NodeID, l.OwnerID, l.OwnerKind, l.FencingToken, ttl)
		if err != nil {
			return err
		}
		if renewed {
			row, err := l.coord.repo.read(ctx, tx, l.NodeID)
			if err != nil {
				return err
			}
			l.ExpiresAtMs = row.ExpiresMs
			return nil
		}
		return classifyLeaseFailure(op, l, l.coord.repo, ctx, tx)
	})
}

// Release frees the lease while the caller's token is current. The row and
// the fencing token are kept, so the next acquisition is strictly higher.
// Releasing a lease that was taken over fails with ErrLeaseLost and never
// frees the successor's lease.
func (l *Lease) Release(ctx context.Context) error {
	const op = "coordination.Lease.Release"

	return l.coord.repo.withLeaseTx(ctx, func(tx *sql.Tx) error {
		released, err := l.coord.repo.release(ctx, tx, l.NodeID, l.OwnerID, l.OwnerKind, l.FencingToken)
		if err != nil {
			return err
		}
		if released {
			return nil
		}
		return classifyLeaseFailure(op, l, l.coord.repo, ctx, tx)
	})
}

// AssertCurrent is the side-effect gate. Callers run it inside their own
// write transaction right before committing a state transition or right
// before authorizing an external side effect. It verifies, atomically with
// the caller's transaction:
//
//   - the node lease row is still owned by this lease's token and owner;
//   - the lease has not expired;
//   - the node's desired generation still equals generation.
//
// A stale token fails with ErrLeaseLost, an elapsed TTL with
// ErrLeaseExpired, and a moved desired generation with
// ErrGenerationChanged. AssertCurrent performs only reads, so a failure
// leaves the caller's transaction free to roll back.
//
// The transaction must be an IMMEDIATE write transaction (as opened by
// database.WithImmediateTx) so the check and the caller's write commit
// atomically. The queries run on context.Background() because the
// transaction carries the caller's context semantics; they are single-row
// reads and cannot block on anything but the database.
func (l *Lease) AssertCurrent(tx *sql.Tx, generation int64) error {
	const op = "coordination.Lease.AssertCurrent"
	if tx == nil {
		return newError(ErrInvalidArgument, op, "transaction is required")
	}
	if generation < 0 {
		return newError(ErrInvalidArgument, op, "generation %d is negative", generation)
	}

	ctx := context.Background()
	row, err := l.coord.repo.read(ctx, tx, l.NodeID)
	if err != nil {
		// The lease row can only vanish through a node deletion; from the
		// caller's point of view the lease is gone.
		if errors.Is(err, ErrAbnormalState) {
			return newError(ErrLeaseLost, op, "lease row for %q is missing", l.NodeID)
		}
		return err
	}
	if row.Token != l.FencingToken || row.OwnerKind != string(l.OwnerKind) || row.OwnerID != l.OwnerID {
		return newError(ErrLeaseLost, op, "token %d is no longer current (now %d)", l.FencingToken, row.Token)
	}
	now, err := l.coord.repo.now(ctx, tx)
	if err != nil {
		return err
	}
	if row.ExpiresMs <= now {
		return newError(ErrLeaseExpired, op, "lease expired at %d, database clock is %d", row.ExpiresMs, now)
	}
	current, err := l.coord.repo.generation(ctx, tx, l.NodeID)
	if err != nil {
		return err
	}
	if current != generation {
		return newError(ErrGenerationChanged, op, "desired generation is %d, want %d", current, generation)
	}
	return nil
}

// classifyLeaseFailure turns a rejected renew/release into the specific
// fencing error: a different token or owner means the lease was lost, an
// elapsed TTL on our own row means the lease expired.
func classifyLeaseFailure(op string, l *Lease, repo *leaseRepo, ctx context.Context, tx *sql.Tx) error {
	row, err := repo.read(ctx, tx, l.NodeID)
	if err != nil {
		return err
	}
	if row.Token != l.FencingToken || row.OwnerKind != string(l.OwnerKind) || row.OwnerID != l.OwnerID {
		return newError(ErrLeaseLost, op, "token %d is no longer current (now %d)", l.FencingToken, row.Token)
	}
	now, err := repo.now(ctx, tx)
	if err != nil {
		return err
	}
	if row.ExpiresMs <= now {
		return newError(ErrLeaseExpired, op, "lease expired at %d, database clock is %d", row.ExpiresMs, now)
	}
	return newError(ErrAbnormalState, op, "lease state change was rejected without an identifiable cause")
}
