CREATE TABLE config_apply_operations (
    id                       TEXT PRIMARY KEY,
    node_id                  TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    state                    TEXT NOT NULL CHECK (state IN (
                                 'VALIDATING','PLANNING','APPLYING_HOT','WRITING_CONFIG',
                                 'RESTARTING','HEALTH_CHECKING','VERIFYING','SUCCEEDED','FAILED')),
    source                   TEXT NOT NULL DEFAULT '',
    desired_sha256           TEXT NOT NULL DEFAULT '',
    applied_sha256           TEXT NOT NULL DEFAULT '',
    candidate_sha256         TEXT NOT NULL DEFAULT '',
    generation               INTEGER NOT NULL DEFAULT 0,
    error_code               TEXT,
    error_message            TEXT NOT NULL DEFAULT '',
    created_at_ms            INTEGER NOT NULL,
    updated_at_ms            INTEGER NOT NULL,
    finished_at_ms           INTEGER
);

CREATE UNIQUE INDEX idx_config_apply_one_active
ON config_apply_operations(node_id)
WHERE state NOT IN ('SUCCEEDED','FAILED');
