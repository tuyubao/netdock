-- NetDock Phase 1.1 schema, migration 0005.
--
-- Raw Xray JSON draft storage for the management API. One current draft per
-- node: the document is editable until it is replaced. The row keeps the
-- exact submitted bytes and their SHA-256; it never carries a filesystem
-- path. Draft content may contain user credentials, so it is stored in the
-- authoritative SQLite database with the same access boundary as the
-- revision files and is never written to logs or audit records.
--
-- The table is added independently of config_revisions because a draft is
-- not a rendered recovery/release revision and must not perturb the
-- (node_id, generation, kind) revision contract. The migration is
-- forward-only and compatible with existing data.

CREATE TABLE config_drafts (
    node_id             TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    content             TEXT NOT NULL,
    content_sha256      TEXT NOT NULL,
    updated_by_admin_id TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);
