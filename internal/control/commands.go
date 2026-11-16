package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/agentproto"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// Command error classes.
var (
	ErrCommandNotFound     = errors.New("control: command does not exist")
	ErrCommandNodeMismatch = errors.New("control: command does not belong to this node")
	ErrCommandTerminal     = errors.New("control: command already has a different terminal result")
	ErrCommandState        = errors.New("control: command state does not accept a result")
	ErrCommandPayload      = errors.New("control: command payload is invalid")
)

// Command is the durable queued work item.
type Command struct {
	ID                   string
	NodeID               string
	Type                 agentproto.CommandType
	PayloadSchemaVersion int
	Generation           int64
	FencingToken         int64
	DeadlineMs           int64
	Payload              json.RawMessage
	PayloadSHA256        string
	State                agentproto.CommandState
	Attempts             int
	LeaseExpiresAtMs     *int64
	Result               json.RawMessage
	ResultSHA256         string
	ErrorCode            string
	CreatedAtMs          int64
	UpdatedAtMs          int64
	FinishedAtMs         *int64
}

// EnqueueRequest is the only accepted command creation input.
type EnqueueRequest struct {
	NodeID         string
	Type           agentproto.CommandType
	Generation     int64
	Deadline       time.Duration
	Payload        any
	IdempotencyKey string
}

// CommandService persists the central command queue.
type CommandService struct {
	db      *sql.DB
	keyring *secret.Keyring
	logger  *slog.Logger
	now     func() time.Time
}

// NewCommandService returns a command service.
func NewCommandService(db *sql.DB, keyring *secret.Keyring, logger *slog.Logger, now func() time.Time) (*CommandService, error) {
	if db == nil || keyring == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "control.NewCommandService", "database and keyring are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &CommandService{db: db, keyring: keyring, logger: logger, now: now}, nil
}

// Enqueue validates, fences, encrypts and stores one command.
func (s *CommandService) Enqueue(ctx context.Context, req EnqueueRequest) (*Command, error) {
	const op = "control.CommandService.Enqueue"
	if !agentproto.ValidCommandType(req.Type) {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrCommandPayload)
	}
	rawPayload, err := json.Marshal(req.Payload)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "encode payload: %v", err)
	}
	if err := agentproto.ValidatePayload(rawPayload); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrCommandPayload)
	}
	digest := agentproto.Digest(rawPayload)
	now := s.now().UnixMilli()
	deadline := time.Duration(0)
	if req.Deadline > 0 {
		deadline = req.Deadline
	} else {
		deadline = 5 * time.Minute
	}
	deadlineMs := s.now().Add(deadline).UnixMilli()
	command := &Command{ID: ulid.Make().String(), NodeID: strings.TrimSpace(req.NodeID),
		Type: req.Type, PayloadSchemaVersion: agentproto.SchemaVersion,
		Generation: req.Generation, DeadlineMs: deadlineMs, Payload: rawPayload,
		PayloadSHA256: digest, State: agentproto.StatePending, CreatedAtMs: now, UpdatedAtMs: now}
	if command.NodeID == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "node_id is required")
	}
	active, err := s.keyring.Active()
	if err != nil {
		return command, err
	}
	ciphertext, nonce, err := active.Seal(rawPayload, []byte(commandAAD(command.ID, "payload")))
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "encrypt command payload: %v", err)
	}
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = "cmd:" + command.ID
	}
	if len(idempotencyKey) > 128 {
		return nil, core.NewError(core.ErrInvalidArgument, op, "idempotency key is too long")
	}
	if existing, err := s.findByIdempotencyKey(ctx, idempotencyKey); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		var managed, revoked int
		if err := tx.QueryRowContext(ctx, `
			SELECT agent_managed, CASE agent_status WHEN 'REVOKED' THEN 1 ELSE 0 END
			FROM nodes WHERE id = ?`, command.NodeID).Scan(&managed, &revoked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNodeNotFound
			}
			return err
		}
		if managed != 1 || revoked == 1 {
			return ErrAgentUnauthorized
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO agent_state (node_id) VALUES (?)`, command.NodeID); err != nil {
			return err
		}
		var fencing int64
		if err := tx.QueryRowContext(ctx, `
			SELECT fencing_token FROM agent_state WHERE node_id = ?`, command.NodeID).Scan(&fencing); err != nil {
			return err
		}
		fencing++
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_state SET fencing_token = ? WHERE node_id = ?`, fencing, command.NodeID); err != nil {
			return err
		}
		command.FencingToken = fencing
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_commands SET state = 'SUPERSEDED', updated_at_ms = ?, finished_at_ms = ?
			WHERE node_id = ? AND type = ? AND state = 'PENDING'`,
			now, now, command.NodeID, string(command.Type)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO agent_commands
				(id, node_id, type, payload_schema_version, generation, fencing_token,
				 deadline_ms, payload_ciphertext, payload_nonce, payload_key_version,
				 payload_sha256, state, created_at_ms, updated_at_ms, idempotency_key)
			VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, 'PENDING', ?, ?, ?)`,
			command.ID, command.NodeID, string(command.Type), command.Generation,
			command.FencingToken, command.DeadlineMs, ciphertext, nonce, active.KeyVersion(),
			digest, now, now, idempotencyKey)
		if err != nil {
			if isUnique(err) {
				return ErrCommandState
			}
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrCommandState) {
			if existing, lookupErr := s.findByIdempotencyKey(ctx, idempotencyKey); lookupErr == nil && existing != nil {
				return existing, nil
			}
		}
		if errors.Is(err, ErrNodeNotFound) || errors.Is(err, ErrAgentUnauthorized) ||
			errors.Is(err, ErrCommandState) {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "enqueue command: %v", err)
	}
	return command, nil
}

func (s *CommandService) findByIdempotencyKey(ctx context.Context, key string) (*Command, error) {
	const op = "control.CommandService.findByIdempotencyKey"
	command, err := scanCommand(s.db.QueryRowContext(ctx, commandColumns+` WHERE idempotency_key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read command: %v", err)
	}
	if len(command.Payload) == 0 {
		payload, err := s.decrypt(command.ID, command.PayloadSHA256, "payload")
		if err != nil {
			return nil, err
		}
		command.Payload = payload
	}
	return command, nil
}

// Lease claims one PENDING command, waiting up to wait for work. It never
// returns two active commands for one node.
func (s *CommandService) Lease(ctx context.Context, nodeID string, wait time.Duration) (*Command, error) {
	const op = "control.CommandService.Lease"
	if wait <= 0 || wait > 25*time.Second {
		wait = 25 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		if err := s.recoverExpired(ctx, nodeID); err != nil {
			return nil, err
		}
		command, err := s.leaseOne(ctx, nodeID)
		if err != nil {
			return nil, err
		}
		if command != nil {
			return command, nil
		}
		if time.Now().After(deadline) {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *CommandService) leaseOne(ctx context.Context, nodeID string) (*Command, error) {
	const op = "control.CommandService.leaseOne"
	now := s.now().UnixMilli()
	var command *Command
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, commandColumns+`
			WHERE node_id = ? AND state = 'PENDING' AND deadline_ms > ?
			ORDER BY created_at_ms ASC, id ASC LIMIT 1`, nodeID, now)
		loaded, err := scanCommand(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leaseExpires := s.now().Add(30 * time.Second).UnixMilli()
		result, err := tx.ExecContext(ctx, `
			UPDATE agent_commands SET state = 'LEASED', attempts = attempts + 1,
				lease_expires_at_ms = ?, updated_at_ms = ?
			WHERE id = ? AND state = 'PENDING'`, leaseExpires, now, loaded.ID)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return nil
		}
		payload, err := s.decrypt(loaded.ID, loaded.PayloadSHA256, "payload")
		if err != nil {
			return err
		}
		loaded.Payload = payload
		loaded.State = agentproto.StateLeased
		loaded.Attempts++
		loaded.LeaseExpiresAtMs = &leaseExpires
		loaded.UpdatedAtMs = now
		command = loaded
		return nil
	})
	if err != nil {
		if core.ClassOf(err) != nil {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "lease command: %v", err)
	}
	return command, nil
}

// RecordResult stores the Agent's terminal result idempotently.
func (s *CommandService) RecordResult(ctx context.Context, nodeID string, result agentproto.CommandResult) (*Command, error) {
	const op = "control.CommandService.RecordResult"
	if err := result.Validate(); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	now := s.now().UnixMilli()
	var command *Command
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		loaded, err := scanCommand(tx.QueryRowContext(ctx, commandColumns+` WHERE id = ?`, result.CommandID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCommandNotFound
		}
		if err != nil {
			return err
		}
		if loaded.NodeID != nodeID || result.NodeID != nodeID {
			return ErrCommandNodeMismatch
		}
		if loaded.State.Terminal() {
			if loaded.ResultSHA256 != "" && result.ResultSHA256 != "" && loaded.ResultSHA256 != result.ResultSHA256 {
				return ErrCommandTerminal
			}
			command = loaded
			return nil
		}
		if loaded.State != agentproto.StateLeased && loaded.State != agentproto.StateRunning &&
			loaded.State != agentproto.StateUnknown {
			return ErrCommandState
		}
		var ciphertext, nonce []byte
		var keyVersion int
		if len(result.Result) > 0 {
			active, err := s.keyring.Active()
			if err != nil {
				return err
			}
			ciphertext, nonce, err = active.Seal(result.Result, []byte(commandAAD(loaded.ID, "result")))
			if err != nil {
				return err
			}
			keyVersion = active.KeyVersion()
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_commands SET state = ?, result_ciphertext = ?, result_nonce = ?,
				result_key_version = ?, result_sha256 = ?, error_code = ?,
				updated_at_ms = ?, finished_at_ms = ?
			WHERE id = ?`,
			string(result.State), ciphertext, nonce, keyVersion, result.ResultSHA256,
			nullable(result.ErrorCode), now, now, loaded.ID); err != nil {
			return err
		}
		loaded.State = result.State
		loaded.ResultSHA256 = result.ResultSHA256
		loaded.ErrorCode = result.ErrorCode
		loaded.Result = result.Result
		loaded.UpdatedAtMs = now
		loaded.FinishedAtMs = &now
		command = loaded
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrCommandNotFound) || errors.Is(err, ErrCommandNodeMismatch) ||
			errors.Is(err, ErrCommandTerminal) || errors.Is(err, ErrCommandState) {
			return nil, err
		}
		return nil, core.NewErrorf(core.ErrUnavailable, op, "record command result: %v", err)
	}
	return command, nil
}

// RecoverExpired turns expired leases into UNKNOWN and expired pending work
// into FAILED. It never re-dispatches a non-idempotent command.
func (s *CommandService) recoverExpired(ctx context.Context, nodeID string) error {
	const op = "control.CommandService.recoverExpired"
	now := s.now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET state = 'UNKNOWN', error_code = 'LEASE_EXPIRED',
			updated_at_ms = ?, finished_at_ms = ?
		WHERE node_id = ? AND state IN ('LEASED','RUNNING')
		  AND lease_expires_at_ms IS NOT NULL AND lease_expires_at_ms <= ?`,
		now, now, nodeID, now); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "expire leases: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET state = 'FAILED', error_code = 'DEADLINE_EXPIRED',
			updated_at_ms = ?, finished_at_ms = ?
		WHERE node_id = ? AND state = 'PENDING' AND deadline_ms <= ?`,
		now, now, nodeID, now); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "expire pending commands: %v", err)
	}
	return nil
}

// Find returns a command with its decrypted payload/result for internal use.
func (s *CommandService) Find(ctx context.Context, commandID string) (*Command, error) {
	const op = "control.CommandService.Find"
	command, err := scanCommand(s.db.QueryRowContext(ctx, commandColumns+` WHERE id = ?`, commandID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCommandNotFound
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read command: %v", err)
	}
	if len(command.Payload) == 0 {
		payload, err := s.decrypt(command.ID, command.PayloadSHA256, "payload")
		if err != nil {
			return nil, err
		}
		command.Payload = payload
	}
	if command.Result == nil && command.ResultSHA256 != "" {
		result, err := s.decrypt(command.ID, command.ResultSHA256, "result")
		if err != nil {
			return nil, err
		}
		command.Result = result
	}
	return command, nil
}

// LatestSuccessful returns the newest successful command of one type with its
// decrypted result. A nil command means the node has not reported that
// observation yet.
func (s *CommandService) LatestSuccessful(ctx context.Context, nodeID string, kind agentproto.CommandType) (*Command, error) {
	const op = "control.CommandService.LatestSuccessful"
	command, err := scanCommand(s.db.QueryRowContext(ctx, commandColumns+`
		WHERE node_id = ? AND type = ? AND state = 'SUCCEEDED'
		ORDER BY finished_at_ms DESC, created_at_ms DESC LIMIT 1`, nodeID, string(kind)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read command: %v", err)
	}
	if command.ResultSHA256 != "" {
		result, err := s.decrypt(command.ID, command.ResultSHA256, "result")
		if err != nil {
			return nil, err
		}
		command.Result = result
	}
	return command, nil
}

// List returns bounded command metadata without payload/result content.
func (s *CommandService) List(ctx context.Context, nodeID, state string, limit int) ([]Command, error) {
	const op = "control.CommandService.List"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := commandColumns + ` WHERE 1=1`
	args := []any{}
	if strings.TrimSpace(nodeID) != "" {
		query += ` AND node_id = ?`
		args = append(args, nodeID)
	}
	if strings.TrimSpace(state) != "" {
		query += ` AND state = ?`
		args = append(args, strings.ToUpper(state))
	}
	query += ` ORDER BY created_at_ms DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read commands: %v", err)
	}
	defer rows.Close()
	out := []Command{}
	for rows.Next() {
		command, err := scanCommand(rows)
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan command: %v", err)
		}
		command.Payload = nil
		command.Result = nil
		out = append(out, *command)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read commands: %v", err)
	}
	return out, nil
}

func (s *CommandService) decrypt(commandID, expectedDigest, part string) (json.RawMessage, error) {
	const op = "control.CommandService.decrypt"
	var ciphertext, nonce []byte
	var keyVersion int
	var query string
	if part == "payload" {
		query = `SELECT payload_ciphertext, payload_nonce, payload_key_version FROM agent_commands WHERE id = ?`
	} else {
		query = `SELECT result_ciphertext, result_nonce, result_key_version FROM agent_commands WHERE id = ?`
	}
	if err := s.db.QueryRowContext(context.Background(), query, commandID).Scan(
		&ciphertext, &nonce, &keyVersion); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read encrypted command: %v", err)
	}
	if len(ciphertext) == 0 {
		return nil, nil
	}
	cipher, err := s.keyring.For(keyVersion)
	if err != nil {
		return nil, err
	}
	plaintext, err := cipher.Open(ciphertext, nonce, []byte(commandAAD(commandID, part)))
	if err != nil {
		return nil, core.NewError(core.ErrInternal, op, "decrypt command content")
	}
	if expectedDigest != "" && agentproto.Digest(plaintext) != expectedDigest {
		return nil, core.NewError(core.ErrInternal, op, "decrypted command content failed its digest")
	}
	return plaintext, nil
}

func nullable(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func commandAAD(commandID, part string) string {
	return "netdock/agent-command/" + commandID + "/" + part
}

const commandColumns = `
	SELECT id, node_id, type, payload_schema_version, generation, fencing_token,
	       deadline_ms, payload_sha256, state, attempts, lease_expires_at_ms,
	       result_sha256, COALESCE(error_code,''), created_at_ms, updated_at_ms,
	       finished_at_ms, payload_ciphertext, payload_nonce, payload_key_version,
	       result_ciphertext, result_nonce, result_key_version
	FROM agent_commands`

func scanCommand(row interface{ Scan(...any) error }) (*Command, error) {
	var (
		command                     Command
		kind, state                 string
		lease, finish               sql.NullInt64
		resultSHA                   sql.NullString
		payloadCipher, payloadNonce []byte
		payloadVersion              sql.NullInt64
		resultCipher, resultNonce   []byte
		resultVersion               sql.NullInt64
	)
	if err := row.Scan(&command.ID, &command.NodeID, &kind, &command.PayloadSchemaVersion,
		&command.Generation, &command.FencingToken, &command.DeadlineMs,
		&command.PayloadSHA256, &state, &command.Attempts, &lease, &resultSHA,
		&command.ErrorCode, &command.CreatedAtMs, &command.UpdatedAtMs, &finish,
		&payloadCipher, &payloadNonce, &payloadVersion,
		&resultCipher, &resultNonce, &resultVersion); err != nil {
		return nil, err
	}
	command.Type = agentproto.CommandType(kind)
	command.State = agentproto.CommandState(state)
	if lease.Valid {
		command.LeaseExpiresAtMs = &lease.Int64
	}
	if finish.Valid {
		command.FinishedAtMs = &finish.Int64
	}
	command.ResultSHA256 = resultSHA.String
	return &command, nil
}
