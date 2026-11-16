CREATE TABLE effective_configs (
    node_id                 TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    editable_content        BLOB,
    editable_ciphertext     BLOB NOT NULL,
    editable_nonce          BLOB NOT NULL,
    key_version             INTEGER NOT NULL,
    desired_sha256          TEXT NOT NULL,
    applied_sha256          TEXT NOT NULL DEFAULT '',
    updated_by_admin_id     TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at_ms           INTEGER NOT NULL,
    updated_at_ms           INTEGER NOT NULL
);
