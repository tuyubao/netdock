-- NetDock Phase 4A, migration 0011.
--
-- Node identity is retained for in-place upgrades. An Agent-managed node uses
-- a dedicated client CA whose private key is encrypted by the existing
-- keyring; inbound TLS material is never stored here.
--
-- Enrollment tokens are one-time bearer secrets: only their HMAC is stored.
-- Client certificates are tracked by serial so revocation is immediate.

ALTER TABLE nodes ADD COLUMN agent_managed INTEGER NOT NULL DEFAULT 0
    CHECK (agent_managed IN (0,1));
ALTER TABLE nodes ADD COLUMN agent_status TEXT NOT NULL DEFAULT 'UNKNOWN'
    CHECK (agent_status IN ('UNKNOWN','ONLINE','OFFLINE','REVOKED','DEGRADED'));
ALTER TABLE nodes ADD COLUMN last_seen_at_ms INTEGER;
ALTER TABLE nodes ADD COLUMN agent_version TEXT NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN agent_capabilities_json TEXT NOT NULL DEFAULT '{}';

CREATE TABLE agent_ca (
    id             TEXT PRIMARY KEY CHECK (id = 'default'),
    cert_pem       TEXT NOT NULL,
    key_ciphertext BLOB NOT NULL,
    key_nonce      BLOB NOT NULL,
    key_version    INTEGER NOT NULL,
    created_at_ms  INTEGER NOT NULL
);

CREATE TABLE agent_certificates (
    id              TEXT PRIMARY KEY,
    node_id         TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    serial_hex      TEXT NOT NULL UNIQUE,
    subject_uri     TEXT NOT NULL,
    not_before_ms   INTEGER NOT NULL,
    not_after_ms    INTEGER NOT NULL,
    issued_at_ms    INTEGER NOT NULL,
    revoked_at_ms   INTEGER,
    revoke_reason   TEXT,
    superseded_by   TEXT
);

CREATE INDEX idx_agent_certificates_node ON agent_certificates(node_id, issued_at_ms);

CREATE TABLE agent_enrollment_tokens (
    id                   TEXT PRIMARY KEY,
    node_id              TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    token_hmac           TEXT NOT NULL UNIQUE,
    label                TEXT NOT NULL DEFAULT '',
    created_by_admin_id  TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms        INTEGER NOT NULL,
    expires_at_ms        INTEGER NOT NULL,
    used_at_ms           INTEGER,
    revoked_at_ms        INTEGER
);

CREATE INDEX idx_agent_enrollment_node ON agent_enrollment_tokens(node_id, created_at_ms);

CREATE TABLE agent_state (
    node_id                 TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    fencing_token           INTEGER NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    last_agent_epoch_id     TEXT,
    last_sequence           INTEGER NOT NULL DEFAULT 0 CHECK (last_sequence >= 0),
    expected_sequence       INTEGER NOT NULL DEFAULT 1 CHECK (expected_sequence >= 0),
    last_sampled_at_ms      INTEGER,
    last_seen_at_ms         INTEGER,
    last_fencing_token      INTEGER NOT NULL DEFAULT 0 CHECK (last_fencing_token >= 0)
);
