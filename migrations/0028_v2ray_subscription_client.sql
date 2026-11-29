CREATE TABLE subscription_client_cards_new (
    config_id  INTEGER NOT NULL REFERENCES subscription_configs(id) ON DELETE CASCADE,
    client     TEXT NOT NULL CHECK (client IN ('clash','surge','v2ray','links','singbox','netdock')),
    enabled    INTEGER NOT NULL CHECK (enabled IN (0,1)),
    position   INTEGER NOT NULL CHECK (position >= 0),
    PRIMARY KEY (config_id, client),
    UNIQUE (config_id, position)
);

INSERT INTO subscription_client_cards_new (config_id,client,enabled,position)
SELECT config_id,client,enabled,position FROM subscription_client_cards;

DROP TABLE subscription_client_cards;
ALTER TABLE subscription_client_cards_new RENAME TO subscription_client_cards;

INSERT INTO subscription_client_cards (config_id,client,enabled,position)
VALUES (1,'v2ray',1,(SELECT COALESCE(MAX(position),-1)+1 FROM subscription_client_cards));

CREATE TABLE client_downloads_new (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 120),
    platform            TEXT NOT NULL CHECK (length(trim(platform)) BETWEEN 1 AND 80),
    url                 TEXT NOT NULL CHECK (url LIKE 'https://%'),
    subscription_format TEXT NOT NULL CHECK (subscription_format IN ('clash','surge','v2ray','singbox','links')),
    enabled             INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    sort_order          INTEGER NOT NULL DEFAULT 0,
    created_by_user_id  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
);

INSERT INTO client_downloads_new
SELECT * FROM client_downloads;
DROP TABLE client_downloads;
ALTER TABLE client_downloads_new RENAME TO client_downloads;
CREATE INDEX idx_client_downloads_visible ON client_downloads(enabled, sort_order, name);
