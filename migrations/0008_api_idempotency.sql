-- Persist protected mutation results so browser/network retries cannot repeat
-- administrative side effects such as restarting Xray.
CREATE TABLE api_idempotency (
    admin_id       TEXT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    method         TEXT NOT NULL,
    route          TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_sha256 TEXT NOT NULL,
    status_code    INTEGER,
    content_type   TEXT,
    response_body  BLOB,
    created_at_ms  INTEGER NOT NULL,
    completed_at_ms INTEGER,
    PRIMARY KEY (admin_id, method, route, idempotency_key)
);

CREATE INDEX idx_api_idempotency_created ON api_idempotency(created_at_ms);
