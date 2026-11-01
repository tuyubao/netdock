// Package agent owns the local Agent process: identity, durable command
// journal, traffic cache and outbound mTLS polling. It never exposes a public
// management listener.
package agent

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/database"
	"netdock/internal/secret"
)

//go:embed migrations/*.sql
var agentMigrations embed.FS

// Local agent command states.
const (
	LocalReceived  = "RECEIVED"
	LocalRunning   = "RUNNING"
	LocalSucceeded = "SUCCEEDED"
	LocalFailed    = "FAILED"
	LocalUnknown   = "UNKNOWN"
)

// Store error classes.
var (
	ErrStaleFencing  = errors.New("agent: command fencing token is stale")
	ErrPayloadDigest = errors.New("agent: command payload digest mismatch")
)

// CommandRecord is the durable local journal row.
type CommandRecord struct {
	CommandID     string
	Type          agentproto.CommandType
	SchemaVersion int
	Generation    int64
	FencingToken  int64
	DeadlineMs    int64
	PayloadSHA256 string
	Payload       json.RawMessage
	State         string
	ReceivedAtMs  int64
	StartedAtMs   *int64
	FinishedAtMs  *int64
	ResultSHA256  string
	Result        json.RawMessage
	ErrorCode     string
}

// Store is the Agent-local SQLite state.
type Store struct {
	db     *sql.DB
	cipher *secret.Cipher
}

// OpenStore opens the Agent database and local encryption key.
func OpenStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("agent: data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("agent: create data directory: %w", err)
	}
	keyPath := filepath.Join(dataDir, "agent.key")
	if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
		if err := secret.GenerateMasterKey(keyPath); err != nil {
			return nil, fmt.Errorf("agent: create local key: %w", err)
		}
	}
	key, err := secret.LoadMasterKey(keyPath)
	if err != nil {
		return nil, err
	}
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		return nil, err
	}
	db, err := database.Open(database.Config{
		Path: filepath.Join(dataDir, "agent.db"), MaxOpenConns: 2, MaxIdleConns: 2, BusyTimeoutMS: 5000,
	})
	if err != nil {
		return nil, err
	}
	sub, err := fs.Sub(agentMigrations, "migrations")
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("agent: open migrations: %w", err)
	}
	if err := database.MigrateFS(context.Background(), db, sub); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, cipher: cipher}, nil
}

// Close closes the Agent database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// AcceptCommand journals a newly leased command. It returns the existing row
// and execute=false for a duplicate command ID, and fails closed for a stale
// fencing token or a payload digest mismatch.
func (s *Store) AcceptCommand(ctx context.Context, command agentproto.Command) (*CommandRecord, bool, error) {
	if agentproto.Digest(command.Payload) != command.PayloadSHA256 {
		return nil, false, ErrPayloadDigest
	}
	var (
		record  *CommandRecord
		execute bool
	)
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		existing, err := scanAgentCommand(tx.QueryRowContext(ctx, agentCommandColumns+` WHERE command_id=?`, command.ID))
		if err == nil {
			record = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		last, err := kvInt(tx, ctx, "last_fencing_token")
		if err != nil {
			return err
		}
		if command.FencingToken <= last {
			return ErrStaleFencing
		}
		ciphertext, nonce, err := s.cipher.Seal(command.Payload, []byte(commandAAD(command.ID, "payload")))
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_commands
				(command_id, type, schema_version, generation, fencing_token, deadline_ms,
				 payload_sha256, payload_ciphertext, payload_nonce, key_version, state, received_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'RECEIVED', ?)`,
			command.ID, string(command.Type), command.PayloadSchemaVersion, command.Generation,
			command.FencingToken, command.DeadlineMs, command.PayloadSHA256,
			ciphertext, nonce, s.cipher.KeyVersion(), now); err != nil {
			return err
		}
		if err := setKV(tx, ctx, "last_fencing_token", strconv.FormatInt(command.FencingToken, 10)); err != nil {
			return err
		}
		record = &CommandRecord{
			CommandID: command.ID, Type: command.Type, SchemaVersion: command.PayloadSchemaVersion,
			Generation: command.Generation, FencingToken: command.FencingToken,
			DeadlineMs: command.DeadlineMs, PayloadSHA256: command.PayloadSHA256,
			Payload: command.Payload, State: LocalReceived, ReceivedAtMs: now,
		}
		execute = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if !execute {
		if len(record.Payload) == 0 {
			payload, err := s.decrypt(record.CommandID, commandAAD(record.CommandID, "payload"),
				"payload_ciphertext", "payload_nonce")
			if err != nil {
				return nil, false, err
			}
			record.Payload = payload
		}
		if record.ResultSHA256 != "" && record.Result == nil {
			result, err := s.decrypt(record.CommandID, commandAAD(record.CommandID, "result"),
				"result_ciphertext", "result_nonce")
			if err != nil {
				return nil, false, err
			}
			record.Result = result
		}
	}
	return record, execute, nil
}

// RecordRejected journals a fail-closed rejection so Control receives an
// explicit result instead of silence.
func (s *Store) RecordRejected(ctx context.Context, command agentproto.Command, code string) (*CommandRecord, error) {
	now := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO agent_commands
			(command_id, type, schema_version, generation, fencing_token, deadline_ms,
			 payload_sha256, payload_ciphertext, payload_nonce, key_version, state,
			 received_at_ms, finished_at_ms, error_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, X'', X'', ?, 'FAILED', ?, ?, ?)`,
		command.ID, string(command.Type), command.PayloadSchemaVersion, command.Generation,
		command.FencingToken, command.DeadlineMs, command.PayloadSHA256,
		s.cipher.KeyVersion(), now, now, code); err != nil {
		return nil, err
	}
	return scanAgentCommand(s.db.QueryRowContext(ctx, agentCommandColumns+` WHERE command_id=?`, command.ID))
}

// MarkRunning durably records that execution started.
func (s *Store) MarkRunning(ctx context.Context, commandID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET state = 'RUNNING', started_at_ms = ?
		WHERE command_id = ? AND state = 'RECEIVED'`, time.Now().UnixMilli(), commandID)
	return err
}

// Finish stores a terminal result.
func (s *Store) Finish(ctx context.Context, commandID, state string, result json.RawMessage,
	resultSHA, errorCode string) error {
	var ciphertext, nonce []byte
	if len(result) > 0 {
		var err error
		ciphertext, nonce, err = s.cipher.Seal(result, []byte(commandAAD(commandID, "result")))
		if err != nil {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET state = ?, result_ciphertext = ?, result_nonce = ?,
			result_sha256 = ?, error_code = ?, finished_at_ms = ?
		WHERE command_id = ? AND state IN ('RECEIVED','RUNNING')`,
		state, ciphertext, nonce, resultSHA, nullable(errorCode), time.Now().UnixMilli(), commandID)
	return err
}

// RecoverRunning converts commands interrupted by an Agent crash into
// UNKNOWN. They are reported but never automatically replayed.
func (s *Store) RecoverRunning(ctx context.Context) (int64, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET state = 'UNKNOWN', error_code = 'AGENT_RESTARTED',
			finished_at_ms = ? WHERE state = 'RUNNING'`, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// UnreportedResult returns the oldest terminal result not yet acknowledged by
// Control.
func (s *Store) UnreportedResult(ctx context.Context) (*CommandRecord, error) {
	record, err := scanAgentCommand(s.db.QueryRowContext(ctx, agentCommandColumns+`
		WHERE reported_at_ms IS NULL AND state IN ('SUCCEEDED','FAILED','UNKNOWN')
		ORDER BY finished_at_ms ASC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if record.ResultSHA256 != "" {
		result, err := s.decrypt(record.CommandID, commandAAD(record.CommandID, "result"),
			"result_ciphertext", "result_nonce")
		if err != nil {
			return nil, err
		}
		record.Result = result
	}
	return record, nil
}

// MarkReported records that Control accepted the result.
func (s *Store) MarkReported(ctx context.Context, commandID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_commands SET reported_at_ms = ? WHERE command_id = ?`,
		time.Now().UnixMilli(), commandID)
	return err
}

// PendingResultCount counts terminal results not acknowledged by Control.
func (s *Store) PendingResultCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_commands
		WHERE reported_at_ms IS NULL AND state IN ('SUCCEEDED','FAILED','UNKNOWN')`).Scan(&count)
	return count, err
}

// LastFencingToken returns the last accepted command fencing token.
func (s *Store) LastFencingToken(ctx context.Context) (int64, error) {
	return kvInt(s.db, ctx, "last_fencing_token")
}

func (s *Store) decrypt(commandID, aad, cipherColumn, nonceColumn string) (json.RawMessage, error) {
	var ciphertext, nonce []byte
	if err := s.db.QueryRowContext(context.Background(), `
		SELECT `+cipherColumn+`, `+nonceColumn+` FROM agent_commands WHERE command_id = ?`,
		commandID).Scan(&ciphertext, &nonce); err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 {
		return nil, nil
	}
	plaintext, err := s.cipher.Open(ciphertext, nonce, []byte(aad))
	if err != nil {
		return nil, fmt.Errorf("agent: decrypt local command content: %w", err)
	}
	return plaintext, nil
}

const agentCommandColumns = `
	SELECT command_id, type, schema_version, generation, fencing_token, deadline_ms,
	       payload_sha256, state, received_at_ms, started_at_ms, finished_at_ms,
	       COALESCE(result_sha256,''), COALESCE(error_code,'')
	FROM agent_commands`

func scanAgentCommand(row interface{ Scan(...any) error }) (*CommandRecord, error) {
	var (
		record            CommandRecord
		kind, state       string
		started, finished sql.NullInt64
	)
	if err := row.Scan(&record.CommandID, &kind, &record.SchemaVersion, &record.Generation,
		&record.FencingToken, &record.DeadlineMs, &record.PayloadSHA256, &state,
		&record.ReceivedAtMs, &started, &finished, &record.ResultSHA256,
		&record.ErrorCode); err != nil {
		return nil, err
	}
	record.Type = agentproto.CommandType(kind)
	record.State = state
	if started.Valid {
		record.StartedAtMs = &started.Int64
	}
	if finished.Valid {
		record.FinishedAtMs = &finished.Int64
	}
	return &record, nil
}

func kvInt(db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ctx context.Context, key string) (int64, error) {
	var value string
	err := db.QueryRowContext(ctx, `SELECT value FROM agent_kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(value, 10, 64)
}

func setKV(tx *sql.Tx, ctx context.Context, key, value string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO agent_kv (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func commandAAD(commandID, part string) string {
	return "netdock/agent-command/" + commandID + "/" + part
}

func nullable(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}
