-- Unified login identities and the first user-portal content model.

ALTER TABLE users ADD COLUMN username TEXT COLLATE NOCASE;
ALTER TABLE users ADD COLUMN password_hash TEXT;
ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'USER'
    CHECK (role IN ('OWNER','ADMIN','USER'));
ALTER TABLE users ADD COLUMN must_change_password INTEGER NOT NULL DEFAULT 0
    CHECK (must_change_password IN (0,1));
ALTER TABLE users ADD COLUMN login_enabled INTEGER NOT NULL DEFAULT 0
    CHECK (login_enabled IN (0,1));
ALTER TABLE users ADD COLUMN archived_at_ms INTEGER;
ALTER TABLE users ADD COLUMN archived_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL;

-- The oldest administrator becomes the only owner. Other legacy management
-- identities become administrators even if an older build allowed >1 OWNER.
INSERT INTO users (
    id, display_name, status, username, password_hash, role,
    must_change_password, login_enabled, created_at_ms, updated_at_ms
)
SELECT
    a.id, a.username, 'ACTIVE', a.username, a.password_hash,
    CASE WHEN a.id = (SELECT id FROM admins ORDER BY created_at_ms, id LIMIT 1)
         THEN 'OWNER' ELSE 'ADMIN' END,
    0, CASE WHEN a.disabled_at_ms IS NULL THEN 1 ELSE 0 END,
    a.created_at_ms, a.updated_at_ms
FROM admins a
WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = a.id);

CREATE UNIQUE INDEX idx_users_username_active
    ON users(username COLLATE NOCASE) WHERE username IS NOT NULL;
CREATE UNIQUE INDEX idx_users_single_owner
    ON users(role) WHERE role = 'OWNER' AND archived_at_ms IS NULL;
CREATE INDEX idx_users_role ON users(role, archived_at_ms);

CREATE TABLE user_sessions (
    id               TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash       TEXT NOT NULL UNIQUE,
    csrf_hash        TEXT NOT NULL,
    created_at_ms    INTEGER NOT NULL,
    expires_at_ms    INTEGER NOT NULL,
    last_seen_at_ms  INTEGER,
    revoked_at_ms    INTEGER
);
INSERT INTO user_sessions (id,user_id,token_hash,csrf_hash,created_at_ms,expires_at_ms,last_seen_at_ms,revoked_at_ms)
SELECT s.id,s.admin_id,s.token_hash,s.csrf_hash,s.created_at_ms,s.expires_at_ms,s.last_seen_at_ms,s.revoked_at_ms
FROM admin_sessions s JOIN users u ON u.id=s.admin_id;
CREATE INDEX idx_user_sessions_user ON user_sessions(user_id);

CREATE TABLE announcements (
    id            TEXT PRIMARY KEY,
    title         TEXT NOT NULL CHECK (length(trim(title)) BETWEEN 1 AND 160),
    body          TEXT NOT NULL CHECK (length(trim(body)) BETWEEN 1 AND 10000),
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    deleted_at_ms INTEGER,
    created_by_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
);
CREATE INDEX idx_announcements_visible ON announcements(enabled, deleted_at_ms, created_at_ms DESC);

CREATE TABLE client_downloads (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 120),
    platform            TEXT NOT NULL CHECK (length(trim(platform)) BETWEEN 1 AND 80),
    url                 TEXT NOT NULL CHECK (url LIKE 'https://%'),
    subscription_format TEXT NOT NULL CHECK (subscription_format IN ('clash','surge','singbox','links')),
    enabled             INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    sort_order          INTEGER NOT NULL DEFAULT 0,
    created_by_user_id  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);
CREATE INDEX idx_client_downloads_visible ON client_downloads(enabled, sort_order, name);
