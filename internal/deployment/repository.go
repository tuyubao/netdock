package deployment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// dbNow is the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`

// Repository persists deployments and their health checks.
type Repository struct {
	db *sql.DB
}

// NewRepository returns a deployment repository.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// Create inserts a deployment row in VALIDATING under the lease fence.
func (r *Repository) Create(ctx context.Context, lease *coordination.Lease, d *Deployment, generation int64) error {
	const op = "deployment.Repository.Create"
	if lease == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		var previous any
		if d.PreviousRevisionID != "" {
			previous = d.PreviousRevisionID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO deployments
				(id, node_id, candidate_revision_id, previous_revision_id,
				 expected_active_hash, fencing_token, state, lease_owner,
				 started_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, `+dbNow+`)`,
			d.ID, d.NodeID, d.CandidateRevisionID, previous, d.ExpectedActiveHash,
			lease.FencingToken, string(d.State), lease.OwnerID); err != nil {
			if isUniqueViolation(err) {
				return ErrDeploymentInProgress
			}
			return core.NewErrorf(core.ErrUnavailable, op, "insert deployment: %v", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT started_at_ms FROM deployments WHERE id = ?`, d.ID).Scan(&d.StartedAtMs); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "read deployment time: %v", err)
		}
		return nil
	})
}

// Transition moves a deployment with a fenced compare-and-swap on the
// expected state.
func (r *Repository) Transition(ctx context.Context, lease *coordination.Lease, id string, from, to State, generation int64, code, message string) error {
	const op = "deployment.Repository.Transition"
	if lease == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		finished := "NULL"
		if to.terminal() {
			finished = dbNow
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE deployments
			SET state = ?, fencing_token = ?, lease_owner = ?,
			    error_code = ?, error_message = ?, finished_at_ms = `+finished+`
			WHERE id = ? AND state = ?`,
			string(to), lease.FencingToken, lease.OwnerID, nullableString(code),
			nullableString(message), id, string(from))
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "transition deployment: %v", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "count transition: %v", err)
		}
		if affected != 1 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// SetPrevious records the previous revision discovered at activation time.
func (r *Repository) SetPrevious(ctx context.Context, lease *coordination.Lease, id, previousID string, generation int64) error {
	const op = "deployment.Repository.SetPrevious"
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		var previous any
		if previousID != "" {
			previous = previousID
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE deployments SET previous_revision_id = ? WHERE id = ?`,
			previous, id); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "set the previous revision: %v", err)
		}
		return nil
	})
}

// AddCheck records one health layer result.
func (r *Repository) AddCheck(ctx context.Context, check Check) error {
	const op = "deployment.Repository.AddCheck"
	details, err := json.Marshal(map[string]string{"detail": check.Detail})
	if err != nil {
		return core.NewErrorf(core.ErrInternal, op, "encode check detail: %v", err)
	}
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO deployment_checks
			(id, deployment_id, phase, check_type, status, duration_ms, details_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, `+dbNow+`)`,
		ulid.Make().String(), check.DeploymentID, string(check.Phase),
		check.CheckType, check.Status, check.DurationMS, string(details)); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "insert check: %v", err)
	}
	return nil
}

// Find returns a deployment by id.
func (r *Repository) Find(ctx context.Context, id string) (*Deployment, error) {
	const op = "deployment.Repository.Find"
	row := r.db.QueryRowContext(ctx, deploymentColumns+` WHERE id = ?`, id)
	deployment, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, op, "deployment %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read deployment: %v", err)
	}
	return deployment, nil
}

// NonTerminal returns the open deployment of a node, or nil.
func (r *Repository) NonTerminal(ctx context.Context, nodeID string) (*Deployment, error) {
	const op = "deployment.Repository.NonTerminal"
	row := r.db.QueryRowContext(ctx, deploymentColumns+`
		WHERE node_id = ? AND state IN ('VALIDATING','READY','APPLYING','VERIFYING','ROLLING_BACK')
		ORDER BY started_at_ms DESC LIMIT 1`, nodeID)
	deployment, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read deployment: %v", err)
	}
	return deployment, nil
}

const deploymentColumns = `
	SELECT id, node_id, candidate_revision_id, COALESCE(previous_revision_id,''),
	       COALESCE(expected_active_hash,''), fencing_token, state, started_at_ms,
	       finished_at_ms, COALESCE(error_code,''), COALESCE(error_message,'')
	FROM deployments`

func scanDeployment(row interface{ Scan(...any) error }) (*Deployment, error) {
	var d Deployment
	var state string
	var finished sql.NullInt64
	if err := row.Scan(&d.ID, &d.NodeID, &d.CandidateRevisionID, &d.PreviousRevisionID,
		&d.ExpectedActiveHash, &d.FencingToken, &state, &d.StartedAtMs,
		&finished, &d.ErrorCode, &d.ErrorMessage); err != nil {
		return nil, err
	}
	d.State = State(state)
	if finished.Valid {
		value := finished.Int64
		d.FinishedAtMs = &value
	}
	return &d, nil
}

// AssertOwnership proves, inside a fenced transaction, that this lease still
// owns the node and that the node still points at the given release
// revision. A stale owner detects a takeover before dispatching any further
// external side effect.
func (r *Repository) AssertOwnership(ctx context.Context, lease *coordination.Lease, generation int64, nodeID, revisionID string) error {
	const op = "deployment.Repository.AssertOwnership"
	if lease == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		var active sql.NullString
		if err := tx.QueryRowContext(ctx,
			`SELECT active_revision_id FROM nodes WHERE id = ?`, nodeID).Scan(&active); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "read the node active revision: %v", err)
		}
		if !active.Valid || active.String != revisionID {
			return ErrOwnershipLost
		}
		return nil
	})
}

// TransitionActive is the final deployment CAS: it additionally requires the
// node to still point at the candidate revision, so a stale owner can never
// mark a superseded deployment ACTIVE.
func (r *Repository) TransitionActive(ctx context.Context, lease *coordination.Lease, id string, from State, generation int64, nodeID, revisionID, code, message string) error {
	const op = "deployment.Repository.TransitionActive"
	if lease == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE deployments
			SET state = 'ACTIVE', fencing_token = ?, lease_owner = ?,
			    error_code = ?, error_message = ?, finished_at_ms = `+dbNow+`
			WHERE id = ? AND state = ?
			  AND EXISTS (SELECT 1 FROM nodes WHERE id = ? AND active_revision_id = ?)`,
			lease.FencingToken, lease.OwnerID, nullableString(code), nullableString(message),
			id, string(from), nodeID, revisionID)
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "activate deployment: %v", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "count activation: %v", err)
		}
		if affected != 1 {
			return ErrOwnershipLost
		}
		return nil
	})
}

func isUniqueViolation(err error) bool {
	return err != nil && stringsContains(err.Error(), "UNIQUE constraint failed")
}

func stringsContains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

var _ = time.Now

// DeploymentForRevision returns the newest deployment of a revision, or
// nil. It makes a replayed publish idempotent.
func (r *Repository) DeploymentForRevision(ctx context.Context, revisionID string) (*Deployment, error) {
	const op = "deployment.Repository.DeploymentForRevision"
	row := r.db.QueryRowContext(ctx, deploymentColumns+`
		WHERE candidate_revision_id = ? ORDER BY started_at_ms DESC LIMIT 1`, revisionID)
	deployment, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read deployment: %v", err)
	}
	return deployment, nil
}

// Latest returns the newest deployment of a node, or nil when the node has
// never been deployed. The database insertion order breaks a timestamp tie,
// so "latest" is stable even when two deployments start in the same
// millisecond.
func (r *Repository) Latest(ctx context.Context, nodeID string) (*Deployment, error) {
	const op = "deployment.Repository.Latest"
	row := r.db.QueryRowContext(ctx, deploymentColumns+`
		WHERE node_id = ? ORDER BY started_at_ms DESC, rowid DESC LIMIT 1`, nodeID)
	deployment, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read the latest deployment: %v", err)
	}
	return deployment, nil
}

// AssertNodeMutable refuses a new mutation when the newest deployment of the
// node is DEGRADED. DEGRADED means the active content is unknown or the
// rollback failed; publishing over it or applying desired user writes would
// overwrite unverified runtime content, so a human must resolve it first.
//
// Callers invoke it after acquiring the node mutation lease, which makes the
// observation stable against a concurrent deployment transition.
func (r *Repository) AssertNodeMutable(ctx context.Context, nodeID string) error {
	const op = "deployment.Repository.AssertNodeMutable"
	latest, err := r.Latest(ctx, nodeID)
	if err != nil {
		return err
	}
	if latest == nil || latest.State != StateDegraded {
		return nil
	}
	return core.NewErrorf(core.ErrDegraded, op,
		"the latest deployment %s of node %q is DEGRADED (%s); new mutations are blocked until it is resolved",
		latest.ID, nodeID, latest.ErrorCode)
}

// ListDeployments returns the newest deployments of a node.
func (r *Repository) ListDeployments(ctx context.Context, nodeID string, limit int) ([]Deployment, error) {
	const op = "deployment.Repository.ListDeployments"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, deploymentColumns+`
		WHERE node_id = ? ORDER BY started_at_ms DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read deployments: %v", err)
	}
	defer rows.Close()
	var deployments []Deployment
	for rows.Next() {
		deployment, err := scanDeployment(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan deployment: %v", err)
		}
		deployments = append(deployments, *deployment)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read deployments: %v", err)
	}
	return deployments, nil
}
