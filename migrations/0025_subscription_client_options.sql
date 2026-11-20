ALTER TABLE subscription_configs ADD COLUMN clash_options_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE subscription_configs ADD COLUMN surge_options_json TEXT NOT NULL DEFAULT '{}';

CREATE TEMP TABLE subscription_policy_group_members_backup AS
SELECT group_id,target,position FROM subscription_policy_group_members;
DROP TABLE subscription_policy_group_members;

CREATE TABLE subscription_policy_groups_new (
    id                  TEXT PRIMARY KEY,
    config_id           INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    name                TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    type                TEXT NOT NULL CHECK (type IN ('select','url_test','fallback','load_balance')),
    position            INTEGER NOT NULL CHECK (position >= 0),
    test_url            TEXT NOT NULL DEFAULT '',
    interval_seconds    INTEGER NOT NULL DEFAULT 0 CHECK (interval_seconds >= 0),
    clash_options_json  TEXT NOT NULL DEFAULT '{}',
    surge_options_json  TEXT NOT NULL DEFAULT '{}',
    UNIQUE (config_id, name),
    UNIQUE (config_id, position)
);
INSERT INTO subscription_policy_groups_new
    (id,config_id,name,type,position,test_url,interval_seconds)
SELECT id,config_id,name,type,position,test_url,interval_seconds FROM subscription_policy_groups;
DROP TABLE subscription_policy_groups;
ALTER TABLE subscription_policy_groups_new RENAME TO subscription_policy_groups;

CREATE TABLE subscription_policy_group_members (
    group_id  TEXT NOT NULL REFERENCES subscription_policy_groups(id) ON DELETE CASCADE,
    target    TEXT NOT NULL,
    position  INTEGER NOT NULL CHECK (position >= 0),
    PRIMARY KEY (group_id, position)
);
INSERT INTO subscription_policy_group_members (group_id,target,position)
SELECT group_id,target,position FROM subscription_policy_group_members_backup;
DROP TABLE subscription_policy_group_members_backup;
