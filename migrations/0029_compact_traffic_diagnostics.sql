-- Applied traffic payloads are transient transport data. Their digest and
-- identity are sufficient for replay protection after accounting succeeds.
UPDATE agent_traffic_batches
SET payload_json = '{}'
WHERE state = 'APPLIED' AND payload_json <> '{}';

CREATE INDEX IF NOT EXISTS idx_agent_traffic_batches_applied_cleanup
ON agent_traffic_batches(applied_at_ms)
WHERE state = 'APPLIED';

-- Older Agents derived epoch IDs from a wall-clock timestamp that varied by
-- milliseconds between probes. That produced one false sequence-gap row for
-- almost every sample. Preserve one conservative incomplete interval per node
-- while removing the duplicated diagnostic records.
CREATE TEMP TABLE compact_sequence_gaps AS
SELECT node_id, MIN(id) AS keep_id, MIN(started_at_ms) AS started_at_ms,
       MAX(COALESCE(ended_at_ms, started_at_ms)) AS ended_at_ms
FROM traffic_gaps
WHERE reason = 'AGENT_SEQUENCE_GAP'
GROUP BY node_id;

UPDATE traffic_gaps
SET started_at_ms = (
        SELECT started_at_ms FROM compact_sequence_gaps WHERE keep_id = traffic_gaps.id
    ),
    ended_at_ms = (
        SELECT ended_at_ms FROM compact_sequence_gaps WHERE keep_id = traffic_gaps.id
    ),
    details_json = '{"source":"migration","note":"legacy duplicate sequence gaps compacted after unstable agent epoch identity"}'
WHERE id IN (SELECT keep_id FROM compact_sequence_gaps);

DELETE FROM traffic_gaps
WHERE reason = 'AGENT_SEQUENCE_GAP'
  AND id NOT IN (SELECT keep_id FROM compact_sequence_gaps);

DROP TABLE compact_sequence_gaps;
