package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"netdock/internal/database"
)

// ConfigStore persists the singleton subscription configuration.
type ConfigStore struct{ db *sql.DB }

func NewConfigStore(db *sql.DB) (*ConfigStore, error) {
	if db == nil {
		return nil, fmt.Errorf("subscription: config database is required")
	}
	return &ConfigStore{db: db}, nil
}

func (s *ConfigStore) Get(ctx context.Context) (*Config, error) {
	return readConfig(ctx, s.db)
}

type configQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readConfig(ctx context.Context, q configQuerier) (*Config, error) {
	cfg := &Config{
		ClientCards: []ClientCard{},
		Groups:      []PolicyGroup{},
		Rules:       []RoutingRule{},
		Clash:       defaultClashOptions(),
		Surge:       defaultSurgeOptions(),
	}
	var clashOptionsJSON, surgeOptionsJSON string
	if err := q.QueryRowContext(ctx, `SELECT revision,title,description,default_policy,clash_mixed_port,
		surge_log_level,clash_options_json,surge_options_json,updated_at_ms,COALESCE(updated_by_admin_id,'') FROM subscription_configs WHERE id=1`).Scan(
		&cfg.Revision, &cfg.Title, &cfg.Description, &cfg.DefaultPolicy, &cfg.ClashMixedPort,
		&cfg.SurgeLogLevel, &clashOptionsJSON, &surgeOptionsJSON, &cfg.UpdatedAtMs, &cfg.UpdatedByAdminID); err != nil {
		return nil, fmt.Errorf("subscription: read config: %w", err)
	}
	if err := decodeOptions(clashOptionsJSON, &cfg.Clash); err != nil {
		return nil, fmt.Errorf("subscription: decode Clash options: %w", err)
	}
	if err := decodeOptions(surgeOptionsJSON, &cfg.Surge); err != nil {
		return nil, fmt.Errorf("subscription: decode Surge options: %w", err)
	}
	rows, err := q.QueryContext(ctx, `SELECT client,enabled,position FROM subscription_client_cards WHERE config_id=1 ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("subscription: read client cards: %w", err)
	}
	for rows.Next() {
		var item ClientCard
		if err := rows.Scan(&item.Client, &item.Enabled, &item.Position); err != nil {
			rows.Close()
			return nil, fmt.Errorf("subscription: scan client card: %w", err)
		}
		cfg.ClientCards = append(cfg.ClientCards, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("subscription: iterate client cards: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("subscription: close client cards: %w", err)
	}

	rows, err = q.QueryContext(ctx, `SELECT id,name,type,position,test_url,interval_seconds,clash_options_json,surge_options_json FROM subscription_policy_groups WHERE config_id=1 ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("subscription: read groups: %w", err)
	}
	for rows.Next() {
		var group PolicyGroup
		var clashJSON, surgeJSON string
		group.Members = []GroupMember{}
		if err := rows.Scan(&group.ID, &group.Name, &group.Type, &group.Position, &group.TestURL, &group.IntervalSeconds, &clashJSON, &surgeJSON); err != nil {
			rows.Close()
			return nil, fmt.Errorf("subscription: scan group: %w", err)
		}
		if err := decodeOptions(clashJSON, &group.Clash); err != nil {
			rows.Close()
			return nil, fmt.Errorf("subscription: decode group Clash options: %w", err)
		}
		if err := decodeOptions(surgeJSON, &group.Surge); err != nil {
			rows.Close()
			return nil, fmt.Errorf("subscription: decode group Surge options: %w", err)
		}
		cfg.Groups = append(cfg.Groups, group)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("subscription: iterate groups: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("subscription: close groups: %w", err)
	}
	for index := range cfg.Groups {
		memberRows, err := q.QueryContext(ctx, `SELECT target,position FROM subscription_policy_group_members WHERE group_id=? ORDER BY position`, cfg.Groups[index].ID)
		if err != nil {
			return nil, fmt.Errorf("subscription: read group members: %w", err)
		}
		for memberRows.Next() {
			var member GroupMember
			if err := memberRows.Scan(&member.Target, &member.Position); err != nil {
				memberRows.Close()
				return nil, fmt.Errorf("subscription: scan group member: %w", err)
			}
			cfg.Groups[index].Members = append(cfg.Groups[index].Members, member)
		}
		if err := memberRows.Err(); err != nil {
			memberRows.Close()
			return nil, fmt.Errorf("subscription: iterate group members: %w", err)
		}
		if err := memberRows.Close(); err != nil {
			return nil, fmt.Errorf("subscription: close group members: %w", err)
		}
	}

	rows, err = q.QueryContext(ctx, `SELECT id,enabled,type,value,policy,no_resolve,position FROM subscription_routing_rules WHERE config_id=1 ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("subscription: read rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rule RoutingRule
		if err := rows.Scan(&rule.ID, &rule.Enabled, &rule.Type, &rule.Value, &rule.Policy, &rule.NoResolve, &rule.Position); err != nil {
			return nil, fmt.Errorf("subscription: scan rule: %w", err)
		}
		cfg.Rules = append(cfg.Rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("subscription: iterate rules: %w", err)
	}
	return cfg, nil
}

func (s *ConfigStore) Replace(ctx context.Context, expectedRevision int64, next Config, adminID string) (*Config, error) {
	clashOptionsJSON, err := encodeOptions(next.Clash)
	if err != nil {
		return nil, fmt.Errorf("subscription: encode Clash options: %w", err)
	}
	surgeOptionsJSON, err := encodeOptions(next.Surge)
	if err != nil {
		return nil, fmt.Errorf("subscription: encode Surge options: %w", err)
	}
	var saved *Config
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE subscription_configs SET revision=revision+1,title=?,description=?,default_policy=?,
			clash_mixed_port=?,surge_log_level=?,clash_options_json=?,surge_options_json=?,updated_at_ms=?,updated_by_admin_id=? WHERE id=1 AND revision=?`,
			next.Title, next.Description, next.DefaultPolicy, next.ClashMixedPort, next.SurgeLogLevel, clashOptionsJSON, surgeOptionsJSON,
			time.Now().UnixMilli(), nullableString(adminID), expectedRevision)
		if err != nil {
			return fmt.Errorf("update config: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("read update result: %w", err)
		}
		if changed != 1 {
			return ErrConfigRevisionConflict
		}
		for _, table := range []string{"subscription_client_cards", "subscription_routing_rules", "subscription_policy_groups"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE config_id=1"); err != nil {
				return fmt.Errorf("replace %s: %w", table, err)
			}
		}
		for _, item := range next.ClientCards {
			if _, err := tx.ExecContext(ctx, `INSERT INTO subscription_client_cards (config_id,client,enabled,position) VALUES (1,?,?,?)`, item.Client, item.Enabled, item.Position); err != nil {
				return fmt.Errorf("insert client card: %w", err)
			}
		}
		for _, group := range next.Groups {
			groupClashJSON, err := encodeOptions(group.Clash)
			if err != nil {
				return fmt.Errorf("encode group Clash options: %w", err)
			}
			groupSurgeJSON, err := encodeOptions(group.Surge)
			if err != nil {
				return fmt.Errorf("encode group Surge options: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO subscription_policy_groups (id,config_id,name,type,position,test_url,interval_seconds,clash_options_json,surge_options_json) VALUES (?,1,?,?,?,?,?,?,?)`,
				group.ID, group.Name, group.Type, group.Position, group.TestURL, group.IntervalSeconds, groupClashJSON, groupSurgeJSON); err != nil {
				return fmt.Errorf("insert group: %w", err)
			}
			for _, member := range group.Members {
				if _, err := tx.ExecContext(ctx, `INSERT INTO subscription_policy_group_members (group_id,target,position) VALUES (?,?,?)`, group.ID, member.Target, member.Position); err != nil {
					return fmt.Errorf("insert group member: %w", err)
				}
			}
		}
		for _, rule := range next.Rules {
			if _, err := tx.ExecContext(ctx, `INSERT INTO subscription_routing_rules (id,config_id,enabled,type,value,policy,no_resolve,position) VALUES (?,1,?,?,?,?,?,?)`,
				rule.ID, rule.Enabled, rule.Type, rule.Value, rule.Policy, rule.NoResolve, rule.Position); err != nil {
				return fmt.Errorf("insert rule: %w", err)
			}
		}
		loaded, err := readConfig(ctx, tx)
		if err != nil {
			return err
		}
		saved = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func decodeOptions(value string, target any) error {
	if value == "" {
		return nil
	}
	return json.Unmarshal([]byte(value), target)
}

func encodeOptions(value any) (string, error) {
	encoded, err := json.Marshal(value)
	return string(encoded), err
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
