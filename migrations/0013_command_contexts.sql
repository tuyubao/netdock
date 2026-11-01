-- NetDock Phase 4C, migration 0013.
--
-- A command may drive a deployment or a user reconciliation. The context row
-- links the durable command to the business subject so the result worker can
-- converge the Control-side state exactly once. Command payloads and results
-- themselves remain encrypted in agent_commands.

CREATE TABLE command_contexts (
    command_id           TEXT PRIMARY KEY REFERENCES agent_commands(id) ON DELETE CASCADE,
    kind                 TEXT NOT NULL CHECK (kind IN ('DEPLOY','RECONCILE')),
    node_id              TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    resource_id          TEXT NOT NULL DEFAULT '',
    generation           INTEGER NOT NULL,
    subject_sha256       TEXT NOT NULL DEFAULT '',
    state                TEXT NOT NULL CHECK (state IN ('PENDING','DONE')),
    fencing_token        INTEGER NOT NULL DEFAULT 0,
    created_at_ms        INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL
);

CREATE INDEX idx_command_contexts_pending
ON command_contexts(state, created_at_ms);
