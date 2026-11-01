-- NetDock Phase 3B/3C/3D, migration 0010.
--
-- Policy automation never mutates the core directly: an action row is the
-- idempotency key of one policy trigger and records exactly which state was
-- reached. A quota decision with an overlapping traffic gap is recorded as
-- SKIPPED_GAP and never guesses a byte count.
--
-- Monitoring events are deduplicated by a stable fingerprint while they are
-- open. Resolution keeps the row for history; a later recurrence inserts a
-- new row because the partial unique index only covers OPEN/ACKNOWLEDGED.
--
-- Diagnostic runs store only normalized, credential-free results.

ALTER TABLE users ADD COLUMN expiry_action TEXT NOT NULL DEFAULT 'NONE'
    CHECK (expiry_action IN ('NONE', 'SUSPEND'));
ALTER TABLE users ADD COLUMN quota_action TEXT NOT NULL DEFAULT 'NONE'
    CHECK (quota_action IN ('NONE', 'SUSPEND'));

CREATE TABLE policy_actions (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    policy_kind     TEXT NOT NULL CHECK (policy_kind IN ('EXPIRY', 'QUOTA')),
    trigger_key     TEXT NOT NULL,
    action          TEXT NOT NULL CHECK (action IN ('SUSPEND')),
    state           TEXT NOT NULL CHECK (state IN (
                        'PENDING','TRIGGERING','SUCCEEDED','SKIPPED_GAP',
                        'SKIPPED_INACTIVE','FAILED','RETRYABLE'
                    )),
    usage_cycle_id  TEXT REFERENCES usage_cycles(id) ON DELETE SET NULL,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    error_code      TEXT,
    details_json    TEXT NOT NULL DEFAULT '{}',
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL,
    UNIQUE (user_id, policy_kind, trigger_key)
);

CREATE INDEX idx_policy_actions_state ON policy_actions(state, updated_at_ms);
CREATE INDEX idx_policy_actions_user ON policy_actions(user_id, updated_at_ms);

CREATE TABLE monitor_events (
    id                        TEXT PRIMARY KEY,
    fingerprint               TEXT NOT NULL,
    kind                      TEXT NOT NULL,
    severity                  TEXT NOT NULL CHECK (severity IN ('INFO','WARNING','CRITICAL')),
    state                     TEXT NOT NULL CHECK (state IN ('OPEN','ACKNOWLEDGED','RESOLVED')),
    node_id                   TEXT,
    resource_type             TEXT NOT NULL DEFAULT '',
    resource_id               TEXT NOT NULL DEFAULT '',
    title                     TEXT NOT NULL,
    details_json              TEXT NOT NULL DEFAULT '{}',
    occurrence_count          INTEGER NOT NULL DEFAULT 1 CHECK (occurrence_count >= 1),
    first_seen_at_ms          INTEGER NOT NULL,
    last_seen_at_ms           INTEGER NOT NULL,
    acknowledged_at_ms        INTEGER,
    acknowledged_by_admin_id  TEXT REFERENCES admins(id) ON DELETE SET NULL,
    resolved_at_ms            INTEGER,
    created_at_ms             INTEGER NOT NULL,
    updated_at_ms             INTEGER NOT NULL
);

CREATE UNIQUE INDEX one_open_monitor_event
ON monitor_events(fingerprint)
WHERE state IN ('OPEN','ACKNOWLEDGED');

CREATE INDEX idx_monitor_events_state ON monitor_events(state, severity, last_seen_at_ms);
CREATE INDEX idx_monitor_events_node ON monitor_events(node_id, state);

CREATE TABLE monitor_webhooks (
    id                TEXT PRIMARY KEY CHECK (id = 'default'),
    url               TEXT NOT NULL,
    secret_ciphertext BLOB NOT NULL,
    secret_nonce      BLOB NOT NULL,
    key_version       INTEGER NOT NULL,
    enabled           INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at_ms     INTEGER NOT NULL,
    updated_at_ms     INTEGER NOT NULL
);

CREATE TABLE monitor_deliveries (
    id                  TEXT PRIMARY KEY,
    event_id            TEXT NOT NULL REFERENCES monitor_events(id) ON DELETE CASCADE,
    webhook_id          TEXT NOT NULL REFERENCES monitor_webhooks(id) ON DELETE CASCADE,
    transition          TEXT NOT NULL CHECK (transition IN ('OPEN','ACKNOWLEDGED','RESOLVED')),
    state               TEXT NOT NULL CHECK (state IN ('PENDING','DELIVERING','SUCCEEDED','FAILED')),
    attempts            INTEGER NOT NULL DEFAULT 0,
    next_attempt_at_ms  INTEGER NOT NULL,
    last_error_code     TEXT,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);

CREATE INDEX idx_monitor_deliveries_due
ON monitor_deliveries(state, next_attempt_at_ms);

CREATE TABLE diagnostic_runs (
    id             TEXT PRIMARY KEY,
    actor_admin_id TEXT REFERENCES admins(id) ON DELETE SET NULL,
    node_id        TEXT NOT NULL,
    inbound_id     TEXT,
    kind           TEXT NOT NULL CHECK (kind IN (
                       'DNS_RESOLVE','TCP_CONNECT','TLS_HANDSHAKE',
                       'XRAY_API_PROBE','PROTOCOL_CANARY'
                   )),
    state          TEXT NOT NULL CHECK (state IN ('SUCCEEDED','FAILED','TIMEOUT','DENIED')),
    started_at_ms  INTEGER NOT NULL,
    finished_at_ms INTEGER NOT NULL,
    results_json   TEXT NOT NULL,
    error_code     TEXT
);

CREATE INDEX idx_diagnostic_runs_node ON diagnostic_runs(node_id, started_at_ms);
