CREATE TABLE usage_user_totals (
    user_id     TEXT PRIMARY KEY REFERENCES users(id) ON DELETE RESTRICT,
    total_bytes INTEGER NOT NULL DEFAULT 0 CHECK (total_bytes >= 0)
);

INSERT INTO usage_user_totals (user_id, total_bytes)
SELECT user_id, COALESCE(SUM(delta_bytes), 0)
FROM usage_ledger
GROUP BY user_id;

CREATE TRIGGER usage_ledger_update_user_total
AFTER INSERT ON usage_ledger
BEGIN
    INSERT INTO usage_user_totals (user_id, total_bytes)
    VALUES (NEW.user_id, NEW.delta_bytes)
    ON CONFLICT(user_id) DO UPDATE
    SET total_bytes = total_bytes + excluded.total_bytes;
END;

CREATE INDEX usage_ledger_time_user_direction
ON usage_ledger(observed_at_ms, user_id, direction, delta_bytes);
