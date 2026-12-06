ALTER TABLE usage_user_totals
ADD COLUMN uplink_bytes INTEGER NOT NULL DEFAULT 0 CHECK (uplink_bytes >= 0);

ALTER TABLE usage_user_totals
ADD COLUMN downlink_bytes INTEGER NOT NULL DEFAULT 0 CHECK (downlink_bytes >= 0);

UPDATE usage_user_totals
SET uplink_bytes = COALESCE((
        SELECT SUM(delta_bytes) FROM usage_ledger
        WHERE usage_ledger.user_id = usage_user_totals.user_id
          AND direction = 'UPLINK'
    ), 0),
    downlink_bytes = COALESCE((
        SELECT SUM(delta_bytes) FROM usage_ledger
        WHERE usage_ledger.user_id = usage_user_totals.user_id
          AND direction = 'DOWNLINK'
    ), 0);

DROP TRIGGER usage_ledger_update_user_total;

CREATE TRIGGER usage_ledger_update_user_total
AFTER INSERT ON usage_ledger
BEGIN
    INSERT INTO usage_user_totals (user_id, total_bytes, uplink_bytes, downlink_bytes)
    VALUES (
        NEW.user_id,
        NEW.delta_bytes,
        CASE WHEN NEW.direction = 'UPLINK' THEN NEW.delta_bytes ELSE 0 END,
        CASE WHEN NEW.direction = 'DOWNLINK' THEN NEW.delta_bytes ELSE 0 END
    )
    ON CONFLICT(user_id) DO UPDATE SET
        total_bytes = total_bytes + excluded.total_bytes,
        uplink_bytes = uplink_bytes + excluded.uplink_bytes,
        downlink_bytes = downlink_bytes + excluded.downlink_bytes;
END;
