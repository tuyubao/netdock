-- Subscription owners are unified users. Ordinary users creating their own
-- subscription therefore must be accepted as token creators as well.
ALTER TABLE subscription_tokens RENAME TO subscription_tokens_legacy;
DROP INDEX idx_subscription_tokens_user;
DROP INDEX idx_subscription_tokens_hmac;

CREATE TABLE subscription_tokens (
    id                   TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hmac           TEXT NOT NULL UNIQUE,
    label                TEXT NOT NULL DEFAULT '',
    created_by_admin_id  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at_ms        INTEGER NOT NULL,
    expires_at_ms        INTEGER,
    revoked_at_ms        INTEGER,
    last_used_at_ms      INTEGER,
    last_client_hash     TEXT,
    CHECK (expires_at_ms IS NULL OR expires_at_ms > created_at_ms)
);

INSERT INTO subscription_tokens (
    id,user_id,token_hmac,label,created_by_admin_id,created_at_ms,
    expires_at_ms,revoked_at_ms,last_used_at_ms,last_client_hash
)
SELECT
    id,user_id,token_hmac,label,created_by_admin_id,created_at_ms,
    expires_at_ms,revoked_at_ms,last_used_at_ms,last_client_hash
FROM subscription_tokens_legacy;

DROP TABLE subscription_tokens_legacy;
CREATE INDEX idx_subscription_tokens_user ON subscription_tokens(user_id);
CREATE INDEX idx_subscription_tokens_hmac ON subscription_tokens(token_hmac);
