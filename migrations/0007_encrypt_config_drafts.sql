-- Encrypt raw Xray drafts because they may contain client credentials.
-- Existing plaintext is retained only until DraftService performs the
-- key-dependent startup migration; new writes use the encrypted columns.
ALTER TABLE config_drafts RENAME TO config_drafts_plaintext;

CREATE TABLE config_drafts (
    node_id             TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    content             TEXT,
    content_ciphertext  BLOB,
    content_nonce       BLOB,
    key_version         INTEGER,
    content_sha256      TEXT NOT NULL,
    updated_by_admin_id TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL,
    CHECK (
        (content IS NOT NULL AND content_ciphertext IS NULL AND content_nonce IS NULL AND key_version IS NULL)
        OR
        (content IS NULL AND content_ciphertext IS NOT NULL AND content_nonce IS NOT NULL AND key_version IS NOT NULL)
    )
);

INSERT INTO config_drafts
    (node_id, content, content_sha256, updated_by_admin_id, created_at_ms, updated_at_ms)
SELECT node_id, content, content_sha256, updated_by_admin_id, created_at_ms, updated_at_ms
FROM config_drafts_plaintext;

DROP TABLE config_drafts_plaintext;
