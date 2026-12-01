package store

import (
	"context"
	"encoding/json"
)

type UsageAutomationPolicy struct {
	Agent         string   `json:"agent"`
	Account       string   `json:"account"`
	Daily         []string `json:"daily"`
	TimeZone      string   `json:"timeZone"`
	AfterReset    bool     `json:"afterReset"`
	WeekReset     bool     `json:"weekReset"`
	ExpiringReset bool     `json:"expiringReset"`
}

type SavedUsageAutomationPolicy struct {
	UsageAutomationPolicy
	Identity  *string `json:"identity"`
	AccountID string  `json:"accountId,omitempty"`
}

type UsageAutomationEntry struct {
	ID      string  `json:"id"`
	Agent   string  `json:"agent"`
	Account string  `json:"account"`
	Kind    string  `json:"kind"`
	At      int64   `json:"at"`
	State   string  `json:"state"`
	Detail  *string `json:"detail"`
}

type UsageAutomationAction struct {
	UsageAutomationEntry
	Request   string  `json:"request"`
	Credit    string  `json:"credit,omitempty"`
	Until     int64   `json:"until"`
	Attempts  int     `json:"attempts"`
	Next      int64   `json:"next"`
	Identity  *string `json:"identity"`
	AccountID string  `json:"accountId,omitempty"`
}

func (s *Store) UsageAutomationPolicies(ctx context.Context) ([]SavedUsageAutomationPolicy, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM usage_automation_policies ORDER BY scope")
	if err != nil {
		return nil, err
	}
	return readJSONRows[SavedUsageAutomationPolicy](rows)
}

func (s *Store) UsageAutomationPolicy(ctx context.Context, agent, account string) (SavedUsageAutomationPolicy, error) {
	var raw string
	var policy SavedUsageAutomationPolicy
	if err := s.db.QueryRowContext(ctx, "SELECT data FROM usage_automation_policies WHERE scope = ?", agent+"/"+account).Scan(&raw); err != nil {
		return policy, err
	}
	err := json.Unmarshal([]byte(raw), &policy)
	return policy, err
}

func (s *Store) SaveUsageAutomationPolicy(ctx context.Context, policy SavedUsageAutomationPolicy) error {
	body, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO usage_automation_policies(scope,data) VALUES (?,?)
		ON CONFLICT(scope) DO UPDATE SET data=excluded.data`, policy.Agent+"/"+policy.Account, string(body))
	return err
}

func (s *Store) RecentUsageAutomation(ctx context.Context) ([]UsageAutomationEntry, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM usage_automation_log ORDER BY at DESC LIMIT 30")
	if err != nil {
		return nil, err
	}
	return readJSONRows[UsageAutomationEntry](rows)
}

func (s *Store) AccountUsageActions(ctx context.Context, agent, account string) ([]UsageAutomationAction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM usage_automation_log
		WHERE json_extract(data,'$.agent') = ? AND json_extract(data,'$.account') = ?`, agent, account)
	if err != nil {
		return nil, err
	}
	return readJSONRows[UsageAutomationAction](rows)
}

func (s *Store) UsageAutomationAction(ctx context.Context, id string) (UsageAutomationAction, error) {
	var raw string
	var action UsageAutomationAction
	if err := s.db.QueryRowContext(ctx, "SELECT data FROM usage_automation_log WHERE id = ?", id).Scan(&raw); err != nil {
		return action, err
	}
	err := json.Unmarshal([]byte(raw), &action)
	return action, err
}

func (s *Store) SaveUsageAutomationAction(ctx context.Context, action UsageAutomationAction) (bool, error) {
	body, err := json.Marshal(action)
	if err != nil {
		return false, err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO usage_automation_log(id,at,data) VALUES (?,?,?)
		ON CONFLICT(id) DO UPDATE SET at=excluded.at, data=excluded.data
		WHERE json_extract(usage_automation_log.data,'$.agent') = ? AND json_extract(usage_automation_log.data,'$.account') = ?`,
		action.ID, action.At, string(body), action.Agent, action.Account)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}

func (s *Store) PruneUsageAutomation(ctx context.Context, before int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM usage_automation_log WHERE at < ?
		AND json_extract(data,'$.state') != 'pending'
		AND id NOT IN (SELECT id FROM usage_automation_log ORDER BY at DESC LIMIT 30)`, before)
	return err
}
