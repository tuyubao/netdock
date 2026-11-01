-- NetDock Phase 4B, migration 0012.
--
-- The command table is the durable queue. Payloads and results are encrypted
-- with the existing keyring because user reconciliation payloads contain
-- credentials; no plaintext secret is stored in the command table.
--
-- A per-node partial unique index guarantees at most one LEASED/RUNNING
-- command, so an Agent cannot execute two side effects concurrently. PENDING
-- commands may queue and are superseded by newer generations of the same type.

CREATE TABLE agent_commands (
    id                      TEXT PRIMARY KEY,
    node_id                 TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    type                    TEXT NOT NULL CHECK (type IN (
                                'OBSERVE_STATUS','RECONCILE_USERS','APPLY_CONFIG',
                                'RESTART_CORE','RUN_DIAGNOSTIC','COLLECT_TRAFFIC'
                            )),
    payload_schema_version  INTEGER NOT NULL CHECK (payload_schema_version = 1),
    generation              INTEGER NOT NULL CHECK (generation >= 0),
    fencing_token           INTEGER NOT NULL CHECK (fencing_token > 0),
    deadline_ms             INTEGER NOT NULL,
    payload_ciphertext      BLOB NOT NULL,
    payload_nonce           BLOB NOT NULL,
    payload_key_version     INTEGER NOT NULL,
    payload_sha256          TEXT NOT NULL,
    state                   TEXT NOT NULL CHECK (state IN (
                                'PENDING','LEASED','RUNNING','SUCCEEDED',
                                'FAILED','UNKNOWN','SUPERSEDED'
                            )),
    attempts                INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    lease_expires_at_ms     INTEGER,
    result_ciphertext       BLOB,
    result_nonce            BLOB,
    result_key_version      INTEGER,
    result_sha256           TEXT,
    error_code              TEXT,
    created_at_ms           INTEGER NOT NULL,
    updated_at_ms           INTEGER NOT NULL,
    finished_at_ms          INTEGER,
    idempotency_key         TEXT NOT NULL UNIQUE
);

CREATE UNIQUE INDEX one_active_agent_command_per_node
ON agent_commands(node_id)
WHERE state IN ('LEASED','RUNNING');

CREATE INDEX idx_agent_commands_queue
ON agent_commands(node_id, state, created_at_ms);

CREATE INDEX idx_agent_commands_state
ON agent_commands(state, updated_at_ms);
