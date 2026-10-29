-- NetDock Phase 1 schema, migration 0001.
--
-- Source of truth: docs/phase1/ARCHITECTURE_DESIGN.md section 4.2 (reviewed
-- logical DDL). Tables are copied verbatim from the reviewed schema; the only
-- deviation is noted inline below.
--
-- Conventions:
--   * All timestamps are UTC Unix milliseconds.
--   * Primary keys are application-generated UUIDv7/ULID text.
--   * This migration is forward-only: it is never downgraded at startup.

-- The migration bookkeeping table is also bootstrapped by the migrator before
-- any migration runs, so it is created idempotently here.
CREATE TABLE IF NOT EXISTS schema_migrations (
    version         INTEGER PRIMARY KEY,
    applied_at_ms   INTEGER NOT NULL
);

CREATE TABLE admins (
    id              TEXT PRIMARY KEY,
    username        TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash   TEXT NOT NULL,
    disabled_at_ms  INTEGER,
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);

CREATE TABLE nodes (
    id                    TEXT PRIMARY KEY,
    name                  TEXT NOT NULL UNIQUE,
    core_type             TEXT NOT NULL CHECK (core_type = 'xray'),
    core_version_required TEXT NOT NULL DEFAULT '26.10.21',
    grpc_endpoint         TEXT NOT NULL,
    active_revision_id    TEXT REFERENCES config_revisions(id) ON DELETE SET NULL,
    desired_generation    INTEGER NOT NULL DEFAULT 0,
    observed_generation   INTEGER NOT NULL DEFAULT 0,
    status                TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL,
    updated_at_ms         INTEGER NOT NULL
);

CREATE TABLE node_mutation_leases (
    node_id             TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    owner_kind          TEXT CHECK (owner_kind IN (
                            'DESIRED_WRITE','USER_OPERATION','CHECKPOINT',
                            'DEPLOYMENT','RECONCILE'
                        )),
    owner_id            TEXT,
    fencing_token       INTEGER NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    acquired_at_ms      INTEGER,
    lease_expires_at_ms INTEGER,
    CHECK (
        (owner_kind IS NULL AND owner_id IS NULL AND acquired_at_ms IS NULL
         AND lease_expires_at_ms IS NULL)
        OR
        (owner_kind IS NOT NULL AND owner_id IS NOT NULL
         AND acquired_at_ms IS NOT NULL
         AND lease_expires_at_ms > acquired_at_ms)
    )
);

CREATE TABLE inbounds (
    id              TEXT PRIMARY KEY,
    node_id         TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    tag             TEXT NOT NULL,
    protocol        TEXT NOT NULL CHECK (protocol IN ('trojan','vless')),
    enabled         INTEGER NOT NULL CHECK (enabled IN (0,1)),
    listen_address  TEXT NOT NULL,
    listen_port     INTEGER NOT NULL CHECK (listen_port BETWEEN 1 AND 65535),
    transport_json  TEXT NOT NULL,
    tls_json        TEXT NOT NULL,
    revision        INTEGER NOT NULL DEFAULT 1,
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL,
    UNIQUE(node_id, tag),
    UNIQUE(node_id, listen_address, listen_port)
);

CREATE TABLE users (
    id              TEXT PRIMARY KEY,
    display_name    TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN (
                        'PENDING','ACTIVE','SUSPENDED','REVOKING','REVOKED','ERROR'
                    )),
    expires_at_ms   INTEGER,
    traffic_limit_bytes INTEGER CHECK (
                        traffic_limit_bytes IS NULL OR traffic_limit_bytes >= 0
                    ),
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);

CREATE TABLE user_credentials (
    id                 TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    inbound_id         TEXT NOT NULL REFERENCES inbounds(id) ON DELETE RESTRICT,
    protocol           TEXT NOT NULL CHECK (protocol IN ('trojan','vless')),
    runtime_key        TEXT NOT NULL UNIQUE,
    secret_ciphertext  BLOB NOT NULL,
    secret_nonce       BLOB NOT NULL,
    key_version        INTEGER NOT NULL,
    desired_present    INTEGER NOT NULL CHECK (desired_present IN (0,1)),
    sync_state         TEXT NOT NULL CHECK (sync_state IN (
                           'PENDING','CHECKPOINTING','APPLYING_RUNTIME',
                           'VERIFYING','IN_SYNC','DRIFTED','ERROR'
                       )),
    observed_present   INTEGER,
    generation         INTEGER NOT NULL,
    last_error_code    TEXT,
    last_error_message TEXT,
    reconciled_at_ms   INTEGER,
    created_at_ms      INTEGER NOT NULL,
    updated_at_ms      INTEGER NOT NULL,
    UNIQUE(user_id, inbound_id)
);

CREATE TABLE runtime_user_operations (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    credential_id       TEXT NOT NULL REFERENCES user_credentials(id) ON DELETE RESTRICT,
    operation           TEXT NOT NULL CHECK (operation IN ('ADD','REMOVE','REPLACE')),
    revoke_mode         TEXT CHECK (revoke_mode IN (
                            'REJECT_NEW','RESTART_CORE_DROP_ALL'
                        )),
    target_generation   INTEGER NOT NULL,
    fencing_token       INTEGER,
    state               TEXT NOT NULL CHECK (state IN (
                            'PENDING','CHECKPOINTING','APPLYING_RUNTIME',
                            'VERIFYING','SUCCEEDED','RETRYABLE','FAILED','SUPERSEDED'
                        )),
    attempts            INTEGER NOT NULL DEFAULT 0,
    next_attempt_at_ms  INTEGER,
    lease_owner         TEXT,
    lease_expires_at_ms INTEGER,
    idempotency_key     TEXT NOT NULL UNIQUE,
    error_code          TEXT,
    error_message       TEXT,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);

CREATE TABLE config_revisions (
    id                   TEXT PRIMARY KEY,
    node_id              TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    generation           INTEGER NOT NULL,
    kind                 TEXT NOT NULL CHECK (kind IN ('DRAFT','RECOVERY','RELEASE')),
    state                TEXT NOT NULL CHECK (state IN (
                             'DRAFT','VALIDATED','ACTIVE','SUPERSEDED','REJECTED'
                         )),
    content_path         TEXT NOT NULL,
    content_sha256       TEXT NOT NULL,
    redacted_diff_json   TEXT,
    validation_json      TEXT,
    created_by_admin_id  TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms        INTEGER NOT NULL,
    UNIQUE(node_id, generation, kind)
);

CREATE INDEX idx_config_revisions_hash
    ON config_revisions(node_id, content_sha256);

CREATE TABLE deployments (
    id                    TEXT PRIMARY KEY,
    node_id               TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    candidate_revision_id TEXT NOT NULL REFERENCES config_revisions(id),
    previous_revision_id  TEXT REFERENCES config_revisions(id),
    expected_active_hash  TEXT,
    fencing_token         INTEGER,
    state                 TEXT NOT NULL CHECK (state IN (
                              'VALIDATING','READY','APPLYING','VERIFYING','ACTIVE',
                              'ROLLING_BACK','ROLLED_BACK','REJECTED','DEGRADED'
                          )),
    lease_owner           TEXT,
    lease_expires_at_ms   INTEGER,
    started_at_ms         INTEGER NOT NULL,
    finished_at_ms        INTEGER,
    error_code            TEXT,
    error_message         TEXT
);

CREATE UNIQUE INDEX one_live_deployment_per_node
ON deployments(node_id)
WHERE state IN ('VALIDATING','READY','APPLYING','VERIFYING','ROLLING_BACK');

CREATE TABLE deployment_checks (
    id              TEXT PRIMARY KEY,
    deployment_id   TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    phase           TEXT NOT NULL CHECK (phase IN ('CANDIDATE','ACTIVE','ROLLBACK')),
    check_type      TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('PASS','FAIL','SKIP')),
    duration_ms     INTEGER NOT NULL,
    details_json    TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE core_epochs (
    id                 TEXT PRIMARY KEY,
    node_id            TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    pid                 INTEGER,
    process_started_ms  INTEGER,
    xray_uptime_seconds INTEGER,
    config_sha256       TEXT,
    reason              TEXT NOT NULL CHECK (reason IN (
                            'DISCOVERED','START','RESTART','COUNTER_RESET','UNKNOWN'
                        )),
    integrity_status    TEXT NOT NULL CHECK (integrity_status IN (
                            'OPEN','COMPLETE','INCOMPLETE'
                        )),
    anomaly_reason      TEXT CHECK (anomaly_reason IN (
                            'API_UNAVAILABLE','UNGRACEFUL_EXIT','COUNTER_RESET',
                            'IDENTITY_AMBIGUOUS','SAMPLE_GAP'
                        )),
    opened_at_ms        INTEGER NOT NULL,
    last_sampled_at_ms  INTEGER,
    incomplete_since_ms INTEGER,
    closed_at_ms        INTEGER,
    CHECK (
        (integrity_status != 'INCOMPLETE') OR anomaly_reason IS NOT NULL
    ),
    UNIQUE(node_id, pid, process_started_ms)
);

CREATE TABLE traffic_cursors (
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    runtime_key         TEXT NOT NULL,
    direction           TEXT NOT NULL CHECK (direction IN ('UPLINK','DOWNLINK')),
    last_counter_bytes  INTEGER NOT NULL CHECK (last_counter_bytes >= 0),
    baseline_kind       TEXT NOT NULL CHECK (baseline_kind IN (
                            'KNOWN_ZERO_NEW_USER','KNOWN_ZERO_NEW_EPOCH',
                            'CONTINUOUS','UNKNOWN_TAKEOVER'
                        )),
    observed_at_ms      INTEGER NOT NULL,
    PRIMARY KEY(node_id, core_epoch_id, runtime_key, direction)
);

CREATE TABLE traffic_gaps (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    runtime_key         TEXT,
    reason              TEXT NOT NULL CHECK (reason IN (
                            'UNKNOWN_TAKEOVER_BASELINE','API_UNAVAILABLE',
                            'COLLECTOR_PAUSED','UNGRACEFUL_EXIT','COUNTER_RESET'
                        )),
    started_at_ms       INTEGER NOT NULL,
    ended_at_ms         INTEGER,
    last_known_counter  INTEGER CHECK (last_known_counter >= 0),
    details_json        TEXT NOT NULL,
    created_at_ms       INTEGER NOT NULL
);

CREATE TABLE usage_ledger (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    user_id             TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    credential_id       TEXT NOT NULL REFERENCES user_credentials(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    direction           TEXT NOT NULL CHECK (direction IN ('UPLINK','DOWNLINK')),
    delta_bytes         INTEGER NOT NULL CHECK (delta_bytes >= 0),
    counter_before      INTEGER NOT NULL CHECK (counter_before >= 0),
    counter_after       INTEGER NOT NULL CHECK (counter_after >= 0),
    observed_at_ms      INTEGER NOT NULL,
    idempotency_key     TEXT NOT NULL UNIQUE,
    source              TEXT NOT NULL DEFAULT 'XRAY_STATS'
);

CREATE INDEX usage_ledger_user_time
ON usage_ledger(user_id, observed_at_ms);

CREATE TABLE usage_cycles (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    starts_at_ms    INTEGER NOT NULL,
    ends_at_ms      INTEGER,
    baseline_bytes  INTEGER NOT NULL DEFAULT 0,
    reason          TEXT NOT NULL CHECK (reason IN ('CREATED','MANUAL_RESET','BILLING')),
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE audit_logs (
    id              TEXT PRIMARY KEY,
    actor_type      TEXT NOT NULL CHECK (actor_type IN ('ADMIN','SYSTEM')),
    actor_id        TEXT,
    action          TEXT NOT NULL,
    resource_type   TEXT NOT NULL,
    resource_id     TEXT,
    request_id      TEXT,
    outcome         TEXT NOT NULL CHECK (outcome IN ('SUCCESS','FAILURE')),
    details_json    TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL
);

CREATE TABLE system_settings (
    key             TEXT PRIMARY KEY,
    value_json      TEXT NOT NULL,
    updated_at_ms   INTEGER NOT NULL
);

-- Append-only enforcement for the traffic ledger.
--
-- The reviewed schema states in section 4.3 that usage_ledger is append-only
-- ("只追加，不 update/delete"). The reviewed DDL expresses that rule in prose
-- only, so these triggers implement it at the storage layer: any attempt to
-- mutate or delete a ledger row is rejected by SQLite itself.
CREATE TRIGGER usage_ledger_reject_update
BEFORE UPDATE ON usage_ledger
BEGIN
    SELECT RAISE(ABORT, 'usage_ledger is append-only');
END;

CREATE TRIGGER usage_ledger_reject_delete
BEFORE DELETE ON usage_ledger
BEGIN
    SELECT RAISE(ABORT, 'usage_ledger is append-only');
END;
