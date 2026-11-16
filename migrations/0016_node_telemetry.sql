-- Latest optional Agent host observation. Older Agents leave this NULL.
ALTER TABLE agent_state ADD COLUMN host_telemetry_json TEXT;
