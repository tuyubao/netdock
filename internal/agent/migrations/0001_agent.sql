-- Agent-local durable state, migration 0001.
--
-- Command payloads and results may contain credentials. They are encrypted
-- with a local key stored beside the agent database (0600) before insertion.
-- The command journal is the deduplication boundary: a command ID is executed
-- at most once, and an interrupted execution is recovered as UNKNOWN rather
-- than blindly replayed.

CREATE TABLE agent_commands (
    command_id      TEXT PRIMARY KEY,
    type            TEXT NOT NULL,
    schema_version  INTEGER NOT NULL,
    generation      INTEGER NOT NULL,
    fencing_token   INTEGER NOT NULL,
    deadline_ms     INTEGER NOT NULL,
    payload_sha256  TEXT NOT NULL,
    payload_ciphertext BLOB NOT NULL,
    payload_nonce   BLOB NOT NULL,
    key_version     INTEGER NOT NULL,
    state           TEXT NOT NULL CHECK (state IN (
                        'RECEIVED','RUNNING','SUCCEEDED','FAILED','UNKNOWN'
                    )),
    received_at_ms  INTEGER NOT NULL,
    started_at_ms   INTEGER,
    finished_at_ms  INTEGER,
    result_sha256   TEXT,
    result_ciphertext BLOB,
    result_nonce    BLOB,
    error_code      TEXT,
    reported_at_ms  INTEGER
);

CREATE INDEX idx_agent_commands_unreported
ON agent_commands(finished_at_ms)
WHERE reported_at_ms IS NULL AND state != 'RECEIVED';

CREATE TABLE agent_kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE agent_traffic_batches (
    agent_epoch_id  TEXT NOT NULL,
    sequence        INTEGER NOT NULL,
    sampled_at_ms   INTEGER NOT NULL,
    payload_sha256  TEXT NOT NULL,
    payload_json    TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL,
    uploaded_at_ms  INTEGER,
    PRIMARY KEY (agent_epoch_id, sequence)
);

CREATE INDEX idx_agent_traffic_pending
ON agent_traffic_batches(uploaded_at_ms, agent_epoch_id, sequence);
