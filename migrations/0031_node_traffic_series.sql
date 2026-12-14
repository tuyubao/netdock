-- Keep node charts on a covering range scan, without reading ledger payloads.
CREATE INDEX IF NOT EXISTS usage_ledger_node_series
ON usage_ledger(node_id, observed_at_ms, direction, delta_bytes);
