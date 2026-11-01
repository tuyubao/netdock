-- NetDock Phase 4D, migration 0014.
--
-- Agent traffic batches are idempotent by (node_id, agent_epoch_id, sequence).
-- The Control only applies counters after recording the batch identity, so a
-- retry cannot double-count. Cache overflow, sequence gaps and lost epochs are
-- explicit traffic-gap reasons, never estimated traffic.

CREATE TABLE agent_traffic_batches (
    node_id          TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    agent_epoch_id   TEXT NOT NULL,
    sequence         INTEGER NOT NULL CHECK (sequence > 0),
    sampled_at_ms    INTEGER NOT NULL,
    payload_sha256   TEXT NOT NULL,
    payload_json     TEXT NOT NULL,
    state            TEXT NOT NULL CHECK (state IN ('PENDING','APPLIED')),
    received_at_ms   INTEGER NOT NULL,
    applied_at_ms    INTEGER,
    PRIMARY KEY (node_id, agent_epoch_id, sequence)
);

CREATE INDEX idx_agent_traffic_batches_pending
ON agent_traffic_batches(state, received_at_ms);

-- Extend the reviewed traffic_gaps reason set with Agent-specific reasons.
-- No foreign key references traffic_gaps; the copy preserves every row.
ALTER TABLE traffic_gaps RENAME TO traffic_gaps_old;

CREATE TABLE traffic_gaps (
    id                  TEXT PRIMARY KEY,
    node_id             TEXT NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    core_epoch_id       TEXT NOT NULL REFERENCES core_epochs(id) ON DELETE RESTRICT,
    runtime_key         TEXT,
    reason              TEXT NOT NULL CHECK (reason IN (
                            'UNKNOWN_TAKEOVER_BASELINE','API_UNAVAILABLE',
                            'COLLECTOR_PAUSED','UNGRACEFUL_EXIT','COUNTER_RESET',
                            'AGENT_CACHE_OVERFLOW','AGENT_SEQUENCE_GAP','AGENT_EPOCH_LOST'
                        )),
    started_at_ms       INTEGER NOT NULL,
    ended_at_ms         INTEGER,
    last_known_counter  INTEGER CHECK (last_known_counter >= 0),
    details_json        TEXT NOT NULL,
    created_at_ms       INTEGER NOT NULL
);

INSERT INTO traffic_gaps
    (id, node_id, core_epoch_id, runtime_key, reason, started_at_ms, ended_at_ms,
     last_known_counter, details_json, created_at_ms)
SELECT id, node_id, core_epoch_id, runtime_key, reason, started_at_ms, ended_at_ms,
       last_known_counter, details_json, created_at_ms
FROM traffic_gaps_old;

DROP TABLE traffic_gaps_old;
