ALTER TABLE subscription_configs ADD COLUMN clash_options_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE subscription_configs ADD COLUMN surge_options_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE subscription_policy_groups ADD COLUMN clash_options_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE subscription_policy_groups ADD COLUMN surge_options_json TEXT NOT NULL DEFAULT '{}';
