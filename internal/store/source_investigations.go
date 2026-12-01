package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"helico/internal/protocol"
)

type InvestigationConfig struct {
	Enabled        bool     `json:"enabled"`
	ProjectPaths   []string `json:"projectPaths"`
	Agent          *string  `json:"agent"`
	Model          *string  `json:"model,omitempty"`
	Effort         *string  `json:"effort,omitempty"`
	ModelProvider  *string  `json:"modelProvider,omitempty"`
	PermissionMode *string  `json:"permissionMode,omitempty"`
	Note           string   `json:"note"`
	DailyLimit     int      `json:"dailyLimit"`
}

type InvestigationSetting struct {
	Provider          string              `json:"provider"`
	Instance          string              `json:"instance"`
	Config            InvestigationConfig `json:"config"`
	Binding           *string             `json:"binding"`
	Scope             *string             `json:"scope"`
	BaselineReady     bool                `json:"baselineReady"`
	Reason            *string             `json:"reason"`
	Message           *string             `json:"message"`
	PossiblyTruncated bool                `json:"possiblyTruncated"`
}

type InvestigationRunInfo struct {
	ID             string  `json:"id"`
	Provider       string  `json:"provider"`
	Instance       string  `json:"instance"`
	Key            string  `json:"key"`
	Title          string  `json:"title"`
	URL            string  `json:"url"`
	Status         string  `json:"status"`
	ConversationID *string `json:"conversationId"`
	Reason         *string `json:"reason"`
	Message        *string `json:"message"`
	Attempts       int     `json:"attempts"`
	RetryAt        *int64  `json:"retryAt"`
	CreatedAt      int64   `json:"createdAt"`
	UpdatedAt      int64   `json:"updatedAt"`
	StartedAt      *int64  `json:"startedAt"`
	CanRetry       bool    `json:"canRetry"`
}

type InvestigationRun struct {
	InvestigationRunInfo
	Binding       string               `json:"binding"`
	Scope         string               `json:"scope"`
	Config        *InvestigationConfig `json:"config"`
	Submitted     bool                 `json:"submitted"`
	ImagesPending bool                 `json:"imagesPending"`
	Aliases       []string             `json:"aliases"`
}

type InvestigationDiscovery struct {
	Issue protocol.SourceIssue
	Run   *InvestigationRun
}

func (s *Store) InvestigationSetting(ctx context.Context, provider, instance string) (*InvestigationSetting, error) {
	return readSourceRow[InvestigationSetting](s.db.QueryRowContext(ctx, "SELECT data FROM source_investigation_settings WHERE id = ?", provider+"/"+instance))
}

func (s *Store) InvestigationSettings(ctx context.Context) ([]InvestigationSetting, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM source_investigation_settings ORDER BY id")
	if err != nil {
		return nil, err
	}
	return readJSONRows[InvestigationSetting](rows)
}

func saveInvestigationSetting(ctx context.Context, writer sourceWriter, setting InvestigationSetting) error {
	return saveSourceValue(ctx, writer, "source_investigation_settings", setting.Provider+"/"+setting.Instance, setting)
}

func (s *Store) SaveInvestigationSetting(ctx context.Context, setting InvestigationSetting, cancel bool) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if cancel {
			if err := cancelInvestigations(ctx, tx, setting, s.now()); err != nil {
				return err
			}
		}
		return saveInvestigationSetting(ctx, tx, setting)
	})
}

func cancelInvestigations(ctx context.Context, writer sourceWriter, setting InvestigationSetting, now int64) error {
	_, err := writer.ExecContext(ctx, `UPDATE source_investigation_runs
		SET data = json_set(data, '$.status', 'cancelled', '$.retryAt', NULL, '$.canRetry', json('false'), '$.updatedAt', ?)
		WHERE instance_key = ? AND json_extract(data, '$.status') IN ('queued', 'retry-wait')`, now, setting.Provider+"/"+setting.Instance)
	return err
}

func (s *Store) InvestigationRun(ctx context.Context, id string) (*InvestigationRun, error) {
	return readSourceRow[InvestigationRun](s.db.QueryRowContext(ctx, "SELECT data FROM source_investigation_runs WHERE id = ?", id))
}

func (s *Store) InvestigationByIssue(ctx context.Context, binding, key string) (*InvestigationRun, error) {
	return readSourceRow[InvestigationRun](s.db.QueryRowContext(ctx, `SELECT data FROM source_investigation_runs
		WHERE id = (SELECT run_id FROM source_investigation_seen WHERE binding = ? AND key = ?)`, binding, key))
}

func (s *Store) InvestigationRuns(ctx context.Context, instance string, active bool) ([]InvestigationRun, error) {
	query := `SELECT data FROM source_investigation_runs
		WHERE (?1 = '' OR instance_key = ?1) AND (NOT ?2 OR json_extract(data, '$.status') IN ('preparing', 'running'))
		ORDER BY json_extract(data, '$.createdAt') DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, query, instance, active)
	if err != nil {
		return nil, err
	}
	return readJSONRows[InvestigationRun](rows)
}

func (s *Store) InvestigationCounts(ctx context.Context, instance string, startOfDay, endOfDay int64) (today, queued int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(json_extract(data, '$.startedAt') >= ? AND json_extract(data, '$.startedAt') < ?), 0),
		COALESCE(SUM(json_extract(data, '$.status') IN ('queued', 'retry-wait')), 0)
		FROM source_investigation_runs WHERE instance_key = ?`, startOfDay, endOfDay, instance).Scan(&today, &queued)
	return
}

func saveInvestigationRun(ctx context.Context, writer sourceWriter, run InvestigationRun) error {
	body, err := json.Marshal(run)
	if err != nil {
		return err
	}
	_, err = writer.ExecContext(ctx, `INSERT INTO source_investigation_runs(id,instance_key,binding,key,data)
		VALUES (?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, run.ID, run.Provider+"/"+run.Instance, run.Binding, run.Key, string(body))
	return err
}

func (s *Store) SaveInvestigationRun(ctx context.Context, run InvestigationRun) error {
	return saveInvestigationRun(ctx, s.db, run)
}

func (s *Store) AcceptInvestigationDiscovery(ctx context.Context, setting InvestigationSetting, binding string, baseline bool, issues []InvestigationDiscovery) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if baseline {
			if err := cancelInvestigations(ctx, tx, setting, s.now()); err != nil {
				return err
			}
		}
		for _, item := range issues {
			var runID any
			if item.Run != nil {
				runID = item.Run.ID
			}
			saved, err := tx.ExecContext(ctx, `INSERT INTO source_investigation_seen(binding, key, run_id)
				VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, binding, item.Issue.Key, runID)
			if err != nil {
				return err
			}
			if count, err := saved.RowsAffected(); err != nil {
				return err
			} else if count != 0 && item.Run != nil {
				if err := saveInvestigationRun(ctx, tx, *item.Run); err != nil {
					return err
				}
			}
		}
		return saveInvestigationSetting(ctx, tx, setting)
	})
}

func (s *Store) AliasInvestigation(ctx context.Context, run InvestigationRun, key string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var owner sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT run_id FROM source_investigation_seen WHERE binding = ? AND key = ?", run.Binding, key).Scan(&owner)
		if err == nil && (!owner.Valid || owner.String != run.ID) {
			return protocol.Reject("source-already-investigated", "问题已处理")
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_investigation_seen(binding, key, run_id)
			VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, run.Binding, key, run.ID); err != nil {
			return err
		}
		run.Aliases = append(run.Aliases, key)
		return saveInvestigationRun(ctx, tx, run)
	})
}
