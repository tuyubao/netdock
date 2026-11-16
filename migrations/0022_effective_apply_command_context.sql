ALTER TABLE command_contexts RENAME TO command_contexts_legacy;
DROP INDEX idx_command_contexts_pending;

CREATE TABLE command_contexts (
    command_id           TEXT PRIMARY KEY REFERENCES agent_commands(id) ON DELETE CASCADE,
    kind                 TEXT NOT NULL CHECK (kind IN ('DEPLOY','RECONCILE','EFFECTIVE_APPLY')),
    node_id              TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    resource_id          TEXT NOT NULL DEFAULT '',
    generation           INTEGER NOT NULL,
    subject_sha256       TEXT NOT NULL DEFAULT '',
    state                TEXT NOT NULL CHECK (state IN ('PENDING','DONE')),
    fencing_token        INTEGER NOT NULL DEFAULT 0,
    created_at_ms        INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL
);

INSERT INTO command_contexts SELECT * FROM command_contexts_legacy;
DROP TABLE command_contexts_legacy;
CREATE INDEX idx_command_contexts_pending ON command_contexts(state, created_at_ms);
