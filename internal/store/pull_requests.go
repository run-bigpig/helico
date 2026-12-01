package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"helico/internal/protocol"
)

func (s *Store) AcceptMergedTask(ctx context.Context, id string) (task protocol.Task, changed bool, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		var previous protocol.TaskStatus
		if err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id = ?", id).Scan(&previous); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		now := s.now()
		result, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'done', auto_run = 0, updated_at = ?
			WHERE id = ? AND status IN ('running', 'review') AND squad_id IS NULL
				AND EXISTS (SELECT 1 FROM task_repos WHERE task_id = tasks.id AND is_reference = 0)
				AND NOT EXISTS (
					SELECT 1 FROM task_repos AS repo
					WHERE repo.task_id = tasks.id AND repo.is_reference = 0 AND NOT EXISTS (
						SELECT 1 FROM pull_requests AS pull
						WHERE pull.task_id = tasks.id AND pull.repo_path = repo.path
							AND json_extract(CASE WHEN json_valid(pull.data) THEN pull.data ELSE '{}' END, '$.status.state') = 'merged'
					)
				)`, now, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		task, err = findTask(ctx, tx, id)
		if err == nil {
			err = recordDashboardRunTransition(ctx, tx, previous, task, now)
		}
		changed = err == nil
		return err
	})
	return task, changed && err == nil, err
}

func (s *Store) PullRequestLinks(ctx context.Context, taskID string) ([]json.RawMessage, error) {
	query := "SELECT data FROM pull_requests WHERE data <> ''"
	var args []any
	if taskID != "" {
		query += " AND task_id = ?"
		args = append(args, taskID)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY task_id, repo_path", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := []json.RawMessage{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if !json.Valid([]byte(data)) {
			return nil, errors.New("invalid stored pull request")
		}
		links = append(links, json.RawMessage(data))
	}
	return links, rows.Err()
}

func (s *Store) PullRequestLink(ctx context.Context, taskID, repoPath string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT data FROM pull_requests WHERE task_id = ? AND repo_path = ? AND data <> ''",
		taskID, repoPath).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(data), err
}

func (s *Store) SuppressedPullRequests(ctx context.Context, taskID, repoPath string) ([]int, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT suppressed FROM pull_requests WHERE task_id = ? AND repo_path = ?",
		taskID, repoPath).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var numbers []int
	err = json.Unmarshal([]byte(raw), &numbers)
	return numbers, err
}

func (s *Store) PutPullRequestLink(ctx context.Context, taskID, repoPath string, number int, data json.RawMessage, refresh bool) (bool, error) {
	if refresh {
		result, err := s.db.ExecContext(ctx, `UPDATE pull_requests SET data = ? WHERE task_id = ? AND repo_path = ?
			AND json_extract(CASE WHEN data = '' THEN '{}' ELSE data END, '$.number') = ?`,
			string(data), taskID, repoPath, number)
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		return count > 0, err
	}
	saved := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var previous, raw string
		err := tx.QueryRowContext(ctx, "SELECT data, suppressed FROM pull_requests WHERE task_id = ? AND repo_path = ?", taskID, repoPath).
			Scan(&previous, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			_, err := tx.ExecContext(ctx, "INSERT INTO pull_requests(task_id, repo_path, data) VALUES (?, ?, ?)", taskID, repoPath, string(data))
			saved = err == nil
			return err
		}
		if err != nil {
			return err
		}
		var hidden []int
		if err := json.Unmarshal([]byte(raw), &hidden); err != nil {
			return err
		}
		if slices.Contains(hidden, number) {
			return nil
		}
		if previous != "" {
			var link struct {
				Number int
				Status *struct{ State string }
			}
			if err := json.Unmarshal([]byte(previous), &link); err != nil {
				return err
			}
			if link.Number == number || link.Status == nil || link.Status.State != "closed" {
				return nil
			}
			if link.Number > 0 && !slices.Contains(hidden, link.Number) {
				hidden = append(hidden, link.Number)
				encoded, _ := json.Marshal(hidden)
				raw = string(encoded)
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE pull_requests SET data = ?, suppressed = ? WHERE task_id = ? AND repo_path = ?",
			string(data), raw, taskID, repoPath)
		saved = err == nil
		return err
	})
	return saved && err == nil, err
}

func (s *Store) UnlinkPullRequest(ctx context.Context, taskID, repoPath string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var data, suppressed string
		err := tx.QueryRowContext(ctx, "SELECT data, suppressed FROM pull_requests WHERE task_id = ? AND repo_path = ? AND data <> ''",
			taskID, repoPath).Scan(&data, &suppressed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var link struct{ Number int }
		var numbers []int
		if json.Unmarshal([]byte(data), &link) != nil || link.Number <= 0 ||
			json.Unmarshal([]byte(suppressed), &numbers) != nil {
			return errors.New("invalid stored pull request")
		}
		if !slices.Contains(numbers, link.Number) {
			numbers = append(numbers, link.Number)
		}
		encoded, _ := json.Marshal(numbers)
		_, err = tx.ExecContext(ctx, "UPDATE pull_requests SET data = '', suppressed = ? WHERE task_id = ? AND repo_path = ?",
			string(encoded), taskID, repoPath)
		return err
	})
}

type WorktreePullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
}

// WorktreePullRequests returns the last recorded host state for each task branch.
func (s *Store) WorktreePullRequests(ctx context.Context) (map[string]map[string]WorktreePullRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, data FROM pull_requests WHERE data <> '' ORDER BY task_id, repo_path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]map[string]WorktreePullRequest)
	for rows.Next() {
		var taskID, data string
		if err := rows.Scan(&taskID, &data); err != nil {
			return nil, err
		}
		var link struct {
			Number     int
			URL        string
			HeadBranch string
			Status     *struct{ State string }
		}
		if json.Unmarshal([]byte(data), &link) != nil || link.Status == nil || link.HeadBranch == "" || link.Number <= 0 {
			continue
		}
		switch link.Status.State {
		case "open", "merged", "closed":
		default:
			continue
		}
		branches := result[taskID]
		if branches == nil {
			branches = make(map[string]WorktreePullRequest)
			result[taskID] = branches
		}
		if _, exists := branches[link.HeadBranch]; !exists {
			branches[link.HeadBranch] = WorktreePullRequest{Number: link.Number, URL: link.URL, State: link.Status.State}
		}
	}
	return result, rows.Err()
}
