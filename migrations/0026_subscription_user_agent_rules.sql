CREATE TEMP TABLE subscription_routing_rules_backup AS
SELECT id,config_id,enabled,type,value,policy,no_resolve,position
FROM subscription_routing_rules;

DROP TABLE subscription_routing_rules;

CREATE TABLE subscription_routing_rules (
    id          TEXT PRIMARY KEY,
    config_id   INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    enabled     INTEGER NOT NULL CHECK (enabled IN (0,1)),
    type        TEXT NOT NULL CHECK (type IN ('domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip','user_agent')),
    value       TEXT NOT NULL,
    policy      TEXT NOT NULL,
    no_resolve  INTEGER NOT NULL CHECK (no_resolve IN (0,1)),
    position    INTEGER NOT NULL CHECK (position >= 0),
    UNIQUE (config_id, position)
);

INSERT INTO subscription_routing_rules
    (id,config_id,enabled,type,value,policy,no_resolve,position)
SELECT id,config_id,enabled,type,value,policy,no_resolve,position
FROM subscription_routing_rules_backup;

DROP TABLE subscription_routing_rules_backup;
