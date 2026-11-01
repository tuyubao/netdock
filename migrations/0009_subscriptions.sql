-- NetDock Phase 3A, migration 0009.
--
-- Public subscription endpoints must never infer an address from a bind
-- address. Operators explicitly publish a node host and an inbound port; a
-- subscription link is only produced when both are present. NULL means "not
-- published", not "use the listener".
--
-- Subscription tokens are bearer secrets in a URL. Only the HMAC-SHA-256
-- fingerprint is stored; the plaintext is returned exactly once by create or
-- rotate. The table intentionally carries no user credential and no token
-- prefix that would narrow an online guess.

ALTER TABLE nodes ADD COLUMN advertised_host TEXT;

ALTER TABLE inbounds ADD COLUMN advertised_port INTEGER
    CHECK (advertised_port IS NULL OR advertised_port BETWEEN 1 AND 65535);

CREATE TABLE subscription_tokens (
    id                   TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hmac           TEXT NOT NULL UNIQUE,
    label                TEXT NOT NULL DEFAULT '',
    created_by_admin_id  TEXT REFERENCES admins(id) ON DELETE SET NULL,
    created_at_ms        INTEGER NOT NULL,
    expires_at_ms        INTEGER,
    revoked_at_ms        INTEGER,
    last_used_at_ms      INTEGER,
    last_client_hash     TEXT,
    CHECK (expires_at_ms IS NULL OR expires_at_ms > created_at_ms)
);

CREATE INDEX idx_subscription_tokens_user ON subscription_tokens(user_id);
CREATE INDEX idx_subscription_tokens_hmac ON subscription_tokens(token_hmac);
