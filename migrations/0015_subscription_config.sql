-- Instance-wide client subscription configuration. User credentials and
-- plaintext bearer tokens never enter these tables.

CREATE TABLE subscription_configs (
    id                    INTEGER PRIMARY KEY CHECK (id = 1),
    revision              INTEGER NOT NULL CHECK (revision >= 1),
    title                 TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 120),
    description           TEXT NOT NULL DEFAULT '' CHECK (length(description) <= 1000),
    default_policy        TEXT NOT NULL,
    clash_mixed_port      INTEGER NOT NULL CHECK (clash_mixed_port BETWEEN 1 AND 65535),
    surge_log_level       TEXT NOT NULL CHECK (surge_log_level IN ('notify','info','verbose','warning')),
    updated_at_ms         INTEGER NOT NULL,
    updated_by_admin_id   TEXT REFERENCES admins(id) ON DELETE SET NULL
);

CREATE TABLE subscription_client_cards (
    config_id  INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    client     TEXT NOT NULL CHECK (client IN ('clash','surge','links','singbox','netdock')),
    enabled    INTEGER NOT NULL CHECK (enabled IN (0,1)),
    position   INTEGER NOT NULL CHECK (position >= 0),
    PRIMARY KEY (config_id, client),
    UNIQUE (config_id, position)
);

CREATE TABLE subscription_policy_groups (
    id                TEXT PRIMARY KEY,
    config_id         INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    name              TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    type              TEXT NOT NULL CHECK (type IN ('select','url_test','fallback')),
    position          INTEGER NOT NULL CHECK (position >= 0),
    test_url          TEXT NOT NULL DEFAULT '',
    interval_seconds  INTEGER NOT NULL DEFAULT 0 CHECK (interval_seconds >= 0),
    UNIQUE (config_id, name),
    UNIQUE (config_id, position)
);

CREATE TABLE subscription_policy_group_members (
    group_id  TEXT NOT NULL REFERENCES subscription_policy_groups(id) ON DELETE CASCADE,
    target    TEXT NOT NULL,
    position  INTEGER NOT NULL CHECK (position >= 0),
    PRIMARY KEY (group_id, position)
);

CREATE TABLE subscription_routing_rules (
    id          TEXT PRIMARY KEY,
    config_id   INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    enabled     INTEGER NOT NULL CHECK (enabled IN (0,1)),
    type        TEXT NOT NULL CHECK (type IN ('domain','domain_suffix','domain_keyword','ip_cidr','ip_cidr6','geoip')),
    value       TEXT NOT NULL,
    policy      TEXT NOT NULL,
    no_resolve  INTEGER NOT NULL CHECK (no_resolve IN (0,1)),
    position    INTEGER NOT NULL CHECK (position >= 0),
    UNIQUE (config_id, position)
);

INSERT INTO subscription_configs
    (id,revision,title,description,default_policy,clash_mixed_port,surge_log_level,updated_at_ms)
VALUES (1,1,'NetDock Subscription','','group-auto',7890,'info',0);

INSERT INTO subscription_client_cards (config_id,client,enabled,position) VALUES
    (1,'clash',1,0),
    (1,'surge',1,1),
    (1,'links',1,2),
    (1,'singbox',0,3),
    (1,'netdock',0,4);

INSERT INTO subscription_policy_groups
    (id,config_id,name,type,position,test_url,interval_seconds)
VALUES ('group-auto',1,'AUTO','select',0,'',0);

INSERT INTO subscription_policy_group_members (group_id,target,position) VALUES
    ('group-auto','ALL_PROXIES',0),
    ('group-auto','DIRECT',1);
