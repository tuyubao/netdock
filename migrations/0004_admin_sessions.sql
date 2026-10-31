-- NetDock Phase 1 schema, migration 0004.
--
-- Task 11 administrator sessions. Only a SHA-256 hash of the session token
-- and of the CSRF token is stored; the plaintext tokens exist only in the
-- response/cookie of the login call. A revoked or expired session is never
-- accepted, and a NetDock restart does not silently drop valid sessions.

CREATE TABLE admin_sessions (
    id               TEXT PRIMARY KEY,
    admin_id         TEXT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    token_hash       TEXT NOT NULL UNIQUE,
    csrf_hash        TEXT NOT NULL,
    created_at_ms    INTEGER NOT NULL,
    expires_at_ms    INTEGER NOT NULL,
    last_seen_at_ms  INTEGER,
    revoked_at_ms    INTEGER
);

CREATE INDEX idx_admin_sessions_admin ON admin_sessions(admin_id);
