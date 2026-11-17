package user

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// Repository is the SQLite persistence layer of the user package. It is the
// only place that reads and writes the user tables, and the only place where
// credential secrets are sealed and opened.
//
// Every timestamp is written from the database clock, matching the lease
// time source of the coordination package.
type Repository struct {
	db            *sql.DB
	cipher        *secret.Cipher
	fingerprinter Fingerprinter
}

// NewRepository returns a repository using the given cipher for credential
// encryption and the given fingerprinter for credential fingerprints.
func NewRepository(db *sql.DB, cipher *secret.Cipher, fingerprinter Fingerprinter) *Repository {
	return &Repository{db: db, cipher: cipher, fingerprinter: fingerprinter}
}

// dbNow returns the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`

// retryBackoff is the delay before a RETRYABLE operation may run again.
const retryBackoff = 5 * time.Second

// --- node and generation ---

func (r *Repository) generationTx(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	var generation int64
	err := tx.QueryRowContext(ctx,
		`SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewErrorf(core.ErrNotFound, "user.Repository.generation", "node %q does not exist", nodeID)
	}
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "user.Repository.generation", "read generation: %v", err)
	}
	return generation, nil
}

// Generation returns the current desired generation of a node.
func (r *Repository) Generation(ctx context.Context, nodeID string) (int64, error) {
	var generation int64
	err := r.db.QueryRowContext(ctx,
		`SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewErrorf(core.ErrNotFound, "user.Repository.Generation", "node %q does not exist", nodeID)
	}
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "user.Repository.Generation", "read generation: %v", err)
	}
	return generation, nil
}

// bumpGenerationTx increments the desired generation of a node and returns
// the new value. Callers hold an IMMEDIATE transaction, so no other writer
// can interleave.
func (r *Repository) bumpGenerationTx(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `
		UPDATE nodes SET desired_generation = desired_generation + 1, updated_at_ms = `+dbNow+`
		WHERE id = ?`, nodeID); err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "user.Repository.bumpGeneration", "increment generation: %v", err)
	}
	return r.generationTx(ctx, tx, nodeID)
}

// --- users ---

func (r *Repository) insertUserTx(ctx context.Context, tx *sql.Tx, user *User) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, display_name, status, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, `+dbNow+`, `+dbNow+`)`,
		user.ID, user.DisplayName, user.Status); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.insertUser", "insert user: %v", err)
	}
	return nil
}

func (r *Repository) findUserTx(ctx context.Context, tx *sql.Tx, id string) (*User, error) {
	var user User
	err := tx.QueryRowContext(ctx, `
		SELECT id, display_name, status, created_at_ms, updated_at_ms
		FROM users WHERE id = ?`, id).Scan(
		&user.ID, &user.DisplayName, &user.Status, &user.CreatedAtMs, &user.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.findUser", "user %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findUser", "read user: %v", err)
	}
	return &user, nil
}

// FindUser returns a user by id.
func (r *Repository) FindUser(ctx context.Context, id string) (*User, error) {
	var user User
	err := r.db.QueryRowContext(ctx, `
		SELECT id, display_name, status, created_at_ms, updated_at_ms
		FROM users WHERE id = ?`, id).Scan(
		&user.ID, &user.DisplayName, &user.Status, &user.CreatedAtMs, &user.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.FindUser", "user %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.FindUser", "read user: %v", err)
	}
	return &user, nil
}

func (r *Repository) updateUserStatusTx(ctx context.Context, tx *sql.Tx, id, status string) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE users SET status = ?, updated_at_ms = `+dbNow+` WHERE id = ?`, status, id); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.updateUserStatus", "update user: %v", err)
	}
	return nil
}

// --- inbounds ---

func (r *Repository) findInboundTx(ctx context.Context, tx *sql.Tx, id string) (*Inbound, error) {
	var inbound Inbound
	var protocol string
	err := tx.QueryRowContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port, transport_json, tls_json
		FROM inbounds WHERE id = ?`, id).Scan(
		&inbound.ID, &inbound.NodeID, &inbound.Tag, &protocol, &inbound.Enabled,
		&inbound.ListenAddress, &inbound.ListenPort, &inbound.TransportJSON, &inbound.TLSJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.findInbound", "inbound %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findInbound", "read inbound: %v", err)
	}
	inbound.Protocol = protocolFromDB(protocol)
	return &inbound, nil
}

// FindInbound returns an inbound by id.
func (r *Repository) FindInbound(ctx context.Context, id string) (*Inbound, error) {
	var inbound Inbound
	var protocol string
	err := r.db.QueryRowContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port, transport_json, tls_json
		FROM inbounds WHERE id = ?`, id).Scan(
		&inbound.ID, &inbound.NodeID, &inbound.Tag, &protocol, &inbound.Enabled,
		&inbound.ListenAddress, &inbound.ListenPort, &inbound.TransportJSON, &inbound.TLSJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.FindInbound", "inbound %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.FindInbound", "read inbound: %v", err)
	}
	inbound.Protocol = protocolFromDB(protocol)
	return &inbound, nil
}

// --- credentials ---

// insertCredentialTx seals the secret, computes the fingerprint and inserts
// the credential row.
func (r *Repository) insertCredentialTx(ctx context.Context, tx *sql.Tx, cred *Credential, secret []byte, generation int64) error {
	if r.cipher == nil {
		return core.NewError(core.ErrInternal, "user.Repository.insertCredential", "no cipher configured")
	}
	ciphertext, nonce, err := r.cipher.Seal(secret, []byte(cred.ID))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "user.Repository.insertCredential", "seal secret: %v", err)
	}
	fingerprint, err := r.fingerprint(secret)
	if err != nil {
		return err
	}
	desiredPresent := 0
	if cred.DesiredPresent {
		desiredPresent = 1
	}
	assigned := 0
	if cred.Assigned {
		assigned = 1
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_credentials
			(id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext,
			 secret_nonce, key_version, desired_present, sync_state,
			 credential_fingerprint, generation, assigned, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, `+dbNow+`, `+dbNow+`)`,
		cred.ID, cred.UserID, cred.InboundID, protocolToDB(cred.Protocol), cred.RuntimeKey,
		ciphertext, nonce, r.cipher.KeyVersion(), desiredPresent, string(cred.SyncState),
		fingerprint, generation, assigned)
	if err != nil {
		if isUniqueViolation(err, "user_credentials.runtime_key") {
			return core.NewErrorf(core.ErrAlreadyExists, "user.Repository.insertCredential",
				"runtime key %q is already taken", cred.RuntimeKey)
		}
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.insertCredential", "insert credential: %v", err)
	}
	cred.Fingerprint = fingerprint
	cred.Generation = generation
	return nil
}

// insertCredentialRaw inserts a credential for an existing user with the
// defaults of a fresh creation. It exists for the tests that pin the
// runtime-key uniqueness rule.
func (r *Repository) insertCredentialRaw(ctx context.Context, id, userID, inboundID, runtimeKey string, secret []byte, generation int64) error {
	cred := &Credential{
		ID: id, UserID: userID, InboundID: inboundID, Protocol: core.ProtocolTrojan,
		RuntimeKey: runtimeKey, DesiredPresent: true, Assigned: true, SyncState: SyncPending,
	}
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		return r.insertCredentialTx(ctx, tx, cred, secret, generation)
	})
}

// fingerprint computes the fingerprint of a secret.
func (r *Repository) fingerprint(secret []byte) (string, error) {
	if r.fingerprinter == nil {
		return "", core.NewError(core.ErrInternal, "user.Repository.fingerprint", "no fingerprinter configured")
	}
	fingerprint, err := r.fingerprinter.Fingerprint(secret)
	if err != nil {
		return "", core.NewErrorf(core.ErrInternal, "user.Repository.fingerprint", "fingerprint secret: %v", err)
	}
	return fingerprint, nil
}

func scanCredential(row interface{ Scan(...any) error }, cred *Credential, wantSecret bool) error {
	var (
		protocol       string
		syncState      string
		verified       string
		desiredPresent int
		assigned       int
		observed       sql.NullInt64
		fingerprint    sql.NullString
		ciphertext     []byte
		nonce          []byte
		keyVersion     int
	)
	err := row.Scan(
		&cred.ID, &cred.UserID, &cred.InboundID, &protocol, &cred.RuntimeKey,
		&ciphertext, &nonce, &keyVersion, &desiredPresent, &syncState,
		&fingerprint, &verified, &observed, &cred.Generation,
		&assigned, &cred.CreatedAtMs, &cred.UpdatedAtMs)
	if err != nil {
		return err
	}
	cred.Protocol = protocolFromDB(protocol)
	cred.SyncState = SyncState(syncState)
	cred.Verified = VerifiedState(verified)
	cred.DesiredPresent = desiredPresent == 1
	cred.Assigned = assigned == 1
	cred.Fingerprint = fingerprint.String
	if observed.Valid {
		present := observed.Int64 == 1
		cred.ObservedPresent = &present
	}
	return nil
}

const credentialColumns = `
	SELECT id, user_id, inbound_id, protocol, runtime_key, secret_ciphertext,
	       secret_nonce, key_version, desired_present, sync_state,
	       COALESCE(credential_fingerprint, ''), credential_verified, observed_present,
	       generation, assigned, created_at_ms, updated_at_ms
	FROM user_credentials`

func (r *Repository) findCredentialTx(ctx context.Context, tx *sql.Tx, id string) (*Credential, error) {
	cred := &Credential{}
	err := scanCredential(tx.QueryRowContext(ctx, credentialColumns+` WHERE id = ?`, id), cred, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.findCredential", "credential %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findCredential", "read credential: %v", err)
	}
	return cred, nil
}

// FindCredential returns a credential with its secret decrypted.
func (r *Repository) FindCredential(ctx context.Context, id string) (*Credential, error) {
	cred := &Credential{}
	err := scanCredential(r.db.QueryRowContext(ctx, credentialColumns+` WHERE id = ?`, id), cred, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.FindCredential", "credential %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.FindCredential", "read credential: %v", err)
	}
	if err := r.openSecret(ctx, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

// FindCredentialByRuntimeKey returns the credential carrying a runtime key.
func (r *Repository) FindCredentialByRuntimeKey(ctx context.Context, runtimeKey string) (*Credential, error) {
	cred := &Credential{}
	err := scanCredential(r.db.QueryRowContext(ctx, credentialColumns+` WHERE runtime_key = ?`, runtimeKey), cred, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "user.Repository.FindCredentialByRuntimeKey",
			"no credential carries runtime key %q", runtimeKey)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.FindCredentialByRuntimeKey", "read credential: %v", err)
	}
	return cred, nil
}

func (r *Repository) findCredentialsByUserTx(ctx context.Context, tx *sql.Tx, userID string) ([]*Credential, error) {
	rows, err := tx.QueryContext(ctx, credentialColumns+` WHERE user_id = ?`, userID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findCredentialsByUser", "read credentials: %v", err)
	}
	defer rows.Close()
	var out []*Credential
	for rows.Next() {
		cred := &Credential{}
		if err := scanCredential(rows, cred, false); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findCredentialsByUser", "scan credential: %v", err)
		}
		out = append(out, cred)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findCredentialsByUser", "read credentials: %v", err)
	}
	return out, nil
}

// openSecret decrypts the credential secret into the in-memory field.
func (r *Repository) openSecret(ctx context.Context, cred *Credential) error {
	if r.cipher == nil {
		return core.NewError(core.ErrInternal, "user.Repository.openSecret", "no cipher configured")
	}
	var (
		ciphertext []byte
		nonce      []byte
		keyVersion int
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT secret_ciphertext, secret_nonce, key_version FROM user_credentials WHERE id = ?`,
		cred.ID).Scan(&ciphertext, &nonce, &keyVersion)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.openSecret", "read ciphertext: %v", err)
	}
	if keyVersion != r.cipher.KeyVersion() {
		return core.NewErrorf(core.ErrInternal, "user.Repository.openSecret",
			"credential was sealed with key version %d, active version is %d", keyVersion, r.cipher.KeyVersion())
	}
	plaintext, err := r.cipher.Open(ciphertext, nonce, []byte(cred.ID))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "user.Repository.openSecret", "decrypt secret: %v", err)
	}
	cred.Secret = plaintext
	return nil
}

// updateCredentialSecretTx re-seals a new secret, recomputes the
// fingerprint and resets the comparison axis: the previous verification
// basis is gone.
func (r *Repository) updateCredentialSecretTx(ctx context.Context, tx *sql.Tx, id string, secret []byte, generation int64) error {
	ciphertext, nonce, err := r.cipher.Seal(secret, []byte(id))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "user.Repository.updateCredentialSecret", "seal secret: %v", err)
	}
	fingerprint, err := r.fingerprint(secret)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE user_credentials SET secret_ciphertext = ?, secret_nonce = ?, key_version = ?,
		       credential_fingerprint = ?, credential_verified = 'UNKNOWN', sync_state = 'PENDING',
		       observed_present = NULL, last_error_code = NULL, last_error_message = NULL,
		       generation = ?, updated_at_ms = `+dbNow+`
		WHERE id = ?`,
		ciphertext, nonce, r.cipher.KeyVersion(), fingerprint, generation, id); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.updateCredentialSecret", "update credential: %v", err)
	}
	return nil
}

// setCredentialDesiredTx flips the desired presence of a credential and
// resets the synchronization axis: a new desired state starts from PENDING.
func (r *Repository) setCredentialDesiredTx(ctx context.Context, tx *sql.Tx, id string, present bool, generation int64) error {
	value := 0
	if present {
		value = 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE user_credentials SET desired_present = ?, sync_state = 'PENDING',
		       credential_verified = 'UNKNOWN', observed_present = NULL,
		       last_error_code = NULL, last_error_message = NULL,
		       generation = ?, updated_at_ms = `+dbNow+`
		WHERE id = ?`, value, generation, id); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.setCredentialDesired", "update credential: %v", err)
	}
	return nil
}

func (r *Repository) setCredentialAssignmentTx(ctx context.Context, tx *sql.Tx, id string, assigned, present bool, generation int64) error {
	assignedValue, presentValue := 0, 0
	if assigned {
		assignedValue = 1
	}
	if present {
		presentValue = 1
	}
	_, err := tx.ExecContext(ctx, `UPDATE user_credentials SET assigned=?, desired_present=?, sync_state='PENDING',
		credential_verified='UNKNOWN', observed_present=NULL, last_error_code=NULL, last_error_message=NULL,
		generation=?, updated_at_ms=`+dbNow+` WHERE id=?`, assignedValue, presentValue, generation, id)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.setCredentialAssignment", "update credential: %v", err)
	}
	return nil
}

// markCredentialSyncTx writes the synchronization result of one credential.
// The presence observation and the credential verification axis are updated
// together with the reconciliation timestamp, all from the database clock.
func (r *Repository) markCredentialSyncTx(ctx context.Context, tx *sql.Tx, id string,
	syncState SyncState, verified VerifiedState, observedPresent *bool, generation int64,
	errorCode, errorMessage string) error {

	var observed any
	if observedPresent != nil {
		if *observedPresent {
			observed = 1
		} else {
			observed = 0
		}
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE user_credentials SET sync_state = ?, credential_verified = ?,
		       observed_present = ?, generation = ?,
		       last_error_code = ?, last_error_message = ?,
		       reconciled_at_ms = `+dbNow+`, updated_at_ms = `+dbNow+`
		WHERE id = ?`,
		string(syncState), string(verified), observed, generation,
		nullableString(errorCode), nullableString(errorMessage), id)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.markCredentialSync", "update credential: %v", err)
	}
	return nil
}

// --- operations ---

func scanOperation(row interface{ Scan(...any) error }, op *Operation) error {
	var (
		kind, state     string
		revokeMode      sql.NullString
		fencingToken    sql.NullInt64
		nextAttemptAtMs sql.NullInt64
		errorCode       sql.NullString
		errorMessage    sql.NullString
	)
	err := row.Scan(
		&op.ID, &op.NodeID, &op.CredentialID, &kind, &revokeMode,
		&op.TargetGeneration, &fencingToken, &state, &op.Attempts, &nextAttemptAtMs,
		&op.IdempotencyKey, &errorCode, &errorMessage, &op.CreatedAtMs, &op.UpdatedAtMs)
	if err != nil {
		return err
	}
	op.Kind = OperationKind(kind)
	op.State = OperationState(state)
	op.RevokeMode = RevokeMode(revokeMode.String)
	op.FencingToken = fencingToken.Int64
	if nextAttemptAtMs.Valid {
		value := nextAttemptAtMs.Int64
		op.NextAttemptAtMs = &value
	}
	op.ErrorCode = errorCode.String
	op.ErrorMessage = errorMessage.String
	return nil
}

const operationColumns = `
	SELECT id, node_id, credential_id, operation, revoke_mode, target_generation,
	       fencing_token, state, attempts, next_attempt_at_ms, idempotency_key,
	       error_code, error_message, created_at_ms, updated_at_ms
	FROM runtime_user_operations`

func (r *Repository) insertOperationTx(ctx context.Context, tx *sql.Tx, op *Operation) error {
	var revokeMode any
	if op.RevokeMode != "" {
		revokeMode = string(op.RevokeMode)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO runtime_user_operations
			(id, node_id, credential_id, operation, revoke_mode, target_generation,
			 state, attempts, idempotency_key, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, 'PENDING', 0, ?, `+dbNow+`, `+dbNow+`)`,
		op.ID, op.NodeID, op.CredentialID, string(op.Kind), revokeMode,
		op.TargetGeneration, op.IdempotencyKey)
	if err != nil {
		if isUniqueViolation(err, "runtime_user_operations.idempotency_key") {
			return core.NewErrorf(core.ErrAlreadyExists, "user.Repository.insertOperation",
				"the idempotency key is already taken")
		}
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.insertOperation", "insert operation: %v", err)
	}
	op.State = OperationStatePending
	return nil
}

func (r *Repository) findOperationByIdempotencyKeyTx(ctx context.Context, tx *sql.Tx, key string) (*Operation, error) {
	op := &Operation{}
	err := scanOperation(tx.QueryRowContext(ctx, operationColumns+` WHERE idempotency_key = ?`, key), op)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.findOperationByIdempotencyKey", "read operation: %v", err)
	}
	return op, nil
}

// nextOperation returns the oldest runnable operation across all nodes, or
// nil when the queue is drained. The order preserves the generation order:
// an older generation is always handled before a newer one.
//
// Operations claimed by a crashed worker (CHECKPOINTING, APPLYING_RUNTIME,
// VERIFYING) are picked up again: every phase of the worker is idempotent,
// so a fresh lease can resume the operation at any point. RETRYABLE
// operations wait out their backoff.
func (r *Repository) nextOperation(ctx context.Context) (*Operation, error) {
	op := &Operation{}
	err := scanOperation(r.db.QueryRowContext(ctx, operationColumns+`
		WHERE state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')
		  AND (next_attempt_at_ms IS NULL OR next_attempt_at_ms <= `+dbNow+`)
		ORDER BY target_generation ASC, created_at_ms ASC, id ASC
		LIMIT 1`), op)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.nextOperation", "read next operation: %v", err)
	}
	return op, nil
}

// supersedeStaleTx marks every open operation of a node whose target
// generation is older than the current generation as SUPERSEDED. The lease
// must be current; the fence rejects a stale owner.
func (r *Repository) supersedeStaleTx(ctx context.Context, tx *sql.Tx, lease *coordination.Lease, nodeID string, currentGeneration int64) (int, error) {
	if err := lease.AssertCurrent(tx, currentGeneration); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations SET state = 'SUPERSEDED', updated_at_ms = `+dbNow+`
		WHERE node_id = ? AND target_generation < ?
		  AND state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`,
		nodeID, currentGeneration)
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "user.Repository.supersedeStale", "supersede operations: %v", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "user.Repository.supersedeStale", "count superseded: %v", err)
	}
	return int(count), nil
}

// transitionOperationTx moves an operation to a new state under the fence:
// the lease must still own the node at the operation's target generation.
// The operation's fencing token is written alongside, so the row itself
// records which owner produced the transition.
func (r *Repository) transitionOperationTx(ctx context.Context, tx *sql.Tx, lease *coordination.Lease, op *Operation, to OperationState) error {
	if err := lease.AssertCurrent(tx, op.TargetGeneration); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations
		SET state = ?, fencing_token = ?, lease_owner = ?, updated_at_ms = `+dbNow+`
		WHERE id = ?`, string(to), lease.FencingToken, lease.OwnerID, op.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.transitionOperation", "transition operation: %v", err)
	}
	op.State = to
	op.FencingToken = lease.FencingToken
	return nil
}

// attemptOperationTx counts one processing attempt. It is always paired with
// the transition into CHECKPOINTING.
func (r *Repository) attemptOperationTx(ctx context.Context, tx *sql.Tx, op *Operation) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations SET attempts = attempts + 1, updated_at_ms = `+dbNow+`
		WHERE id = ?`, op.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.attemptOperation", "count attempt: %v", err)
	}
	op.Attempts++
	return nil
}

// markOperationRetryableTx leaves the operation recoverable with a backoff
// and the classified, redacted error.
func (r *Repository) markOperationRetryableTx(ctx context.Context, tx *sql.Tx, lease *coordination.Lease, op *Operation, errorCode, errorMessage string) error {
	if err := lease.AssertCurrent(tx, op.TargetGeneration); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations
		SET state = 'RETRYABLE', fencing_token = ?, lease_owner = ?,
		    next_attempt_at_ms = `+dbNow+` + ?, error_code = ?, error_message = ?,
		    updated_at_ms = `+dbNow+`
		WHERE id = ?`,
		lease.FencingToken, lease.OwnerID, retryBackoff.Milliseconds(),
		nullableString(errorCode), nullableString(errorMessage), op.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.markOperationRetryable", "mark operation retryable: %v", err)
	}
	op.State = OperationStateRetryable
	op.ErrorCode = errorCode
	op.ErrorMessage = errorMessage
	return nil
}

// markOperationFailedTx ends the operation: the desired state as it stands
// cannot be applied.
func (r *Repository) markOperationFailedTx(ctx context.Context, tx *sql.Tx, lease *coordination.Lease, op *Operation, errorCode, errorMessage string) error {
	if err := r.transitionOperationTx(ctx, tx, lease, op, OperationStateFailed); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations SET error_code = ?, error_message = ?, updated_at_ms = `+dbNow+`
		WHERE id = ?`, nullableString(errorCode), nullableString(errorMessage), op.ID); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.markOperationFailed", "mark operation failed: %v", err)
	}
	op.ErrorCode = errorCode
	op.ErrorMessage = errorMessage
	return nil
}

// openOperationsForCredentialTx lists the operations that still represent
// outstanding work for one credential. The reconciler uses it to avoid
// creating duplicate corrective operations.
func (r *Repository) openOperationsForCredentialTx(ctx context.Context, tx *sql.Tx, credentialID string) ([]*Operation, error) {
	rows, err := tx.QueryContext(ctx, operationColumns+`
		WHERE credential_id = ?
		  AND state IN ('PENDING','RETRYABLE','CHECKPOINTING','APPLYING_RUNTIME','VERIFYING')`,
		credentialID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.openOperationsForCredential", "read operations: %v", err)
	}
	defer rows.Close()
	var out []*Operation
	for rows.Next() {
		op := &Operation{}
		if err := scanOperation(rows, op); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.openOperationsForCredential", "scan operation: %v", err)
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "user.Repository.openOperationsForCredential", "read operations: %v", err)
	}
	return out, nil
}

// --- helpers ---

func isUniqueViolation(err error, column string) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: "+column)
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// MarkRuntimeMissing marks desired credentials that the restored previous
// configuration does not contain as DRIFTED with an observed absence. It is
// the honest state after a rollback: the previous revision is active, but
// the current desired users are not in it, and the next reconciliation has
// to converge them.
func (r *Repository) MarkRuntimeMissing(ctx context.Context, runtimeKeys []string) error {
	if len(runtimeKeys) == 0 {
		return nil
	}
	const op = "user.Repository.MarkRuntimeMissing"
	return database.WithImmediateTx(ctx, r.db, func(tx *sql.Tx) error {
		for _, key := range runtimeKeys {
			if _, err := tx.ExecContext(ctx, `
				UPDATE user_credentials
				SET sync_state = 'DRIFTED', credential_verified = 'UNKNOWN',
				    observed_present = 0,
				    last_error_code = 'ROLLBACK_DESIRED_DRIFT',
				    last_error_message = 'the restored revision does not contain this desired user',
				    reconciled_at_ms = `+dbNow+`, updated_at_ms = `+dbNow+`
				WHERE runtime_key = ? AND desired_present = 1`, key); err != nil {
				return core.NewErrorf(core.ErrUnavailable, op, "mark runtime drift: %v", err)
			}
		}
		return nil
	})
}

// FindOperation returns one runtime user operation.
func (r *Repository) FindOperation(ctx context.Context, id string) (*Operation, error) {
	const op = "user.Repository.FindOperation"
	operation := &Operation{}
	err := scanOperation(r.db.QueryRowContext(ctx, operationColumns+` WHERE id = ?`, id), operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, op, "operation %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read operation: %v", err)
	}
	return operation, nil
}

// findOperationTx returns one operation inside the caller's transaction.
func (r *Repository) findOperationTx(ctx context.Context, tx *sql.Tx, id string) (*Operation, error) {
	const op = "user.Repository.findOperation"
	operation := &Operation{}
	err := scanOperation(tx.QueryRowContext(ctx, operationColumns+` WHERE id = ?`, id), operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, op, "operation %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read operation: %v", err)
	}
	return operation, nil
}

// requeueOperationTx returns a RETRYABLE or FAILED operation to the queue
// with a fresh attempt budget. The state CAS makes the transition atomic with
// the lease fence check the caller already performed.
func (r *Repository) requeueOperationTx(ctx context.Context, tx *sql.Tx, id string) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE runtime_user_operations
		SET state = 'PENDING', attempts = 0, next_attempt_at_ms = `+dbNow+`,
		    error_code = NULL, error_message = NULL,
		    lease_owner = NULL, lease_expires_at_ms = NULL, fencing_token = NULL,
		    updated_at_ms = `+dbNow+`
		WHERE id = ? AND state IN ('RETRYABLE','FAILED')`, id)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.requeueOperation", "requeue operation: %v", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "user.Repository.requeueOperation", "count requeue: %v", err)
	}
	if affected != 1 {
		return ErrOperationNotRetryable
	}
	return nil
}
