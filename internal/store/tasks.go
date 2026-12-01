package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"helico/internal/protocol"
)

const taskSelect = `SELECT id, title, slug, details, status, agent, squad_id, derived_from, abandon_reason,
	source, source_snapshot, channel_source, images, awaiting_input, auto_run, plan, launch, attempts,
	(SELECT id FROM conversations WHERE task_id = tasks.id ORDER BY created_at DESC LIMIT 1),
	created_at, updated_at FROM tasks`

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readJSON(raw sql.NullString, fallback, shape, column string) json.RawMessage {
	if !raw.Valid {
		return json.RawMessage(fallback)
	}
	value := strings.TrimSpace(raw.String)
	if json.Valid([]byte(value)) && strings.HasPrefix(value, shape) {
		return json.RawMessage(value)
	}
	log.Printf("unreadable %s; treating it as empty", column)
	return json.RawMessage(fallback)
}

func selectTasks(ctx context.Context, db queryer, suffix string, args ...any) ([]protocol.Task, error) {
	rows, err := db.QueryContext(ctx, taskSelect+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]protocol.Task, 0)
	for rows.Next() {
		var task protocol.Task
		var source, snapshot, channel, images, plan, launch, attempts sql.NullString
		if err := rows.Scan(&task.ID, &task.Title, &task.Slug, &task.Details, &task.Status, &task.Agent,
			&task.SquadID, &task.DerivedFrom, &task.AbandonReason, &source, &snapshot, &channel, &images,
			&task.AwaitingInput, &task.AutoRun, &plan, &launch, &attempts, &task.ConversationID,
			&task.CreatedAt, &task.UpdatedAt); err != nil {
			return nil, err
		}
		task.Source = readJSON(source, "null", "{", "task source")
		task.SourceSnapshot = readJSON(snapshot, "null", "{", "task source snapshot")
		task.ChannelSource = readJSON(channel, "null", "{", "task channel source")
		task.Images = readJSON(images, "[]", "[", "task images")
		task.Plan = readJSON(plan, "null", "{", "task plan")
		task.Launch = readJSON(launch, "{}", "{", "task launch")
		task.Attempts = readJSON(attempts, "[]", "[", "task attempts")
		task.Repos = []protocol.TaskRepo{}
		task.DependsOn = []string{}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil || len(tasks) == 0 {
		return tasks, err
	}

	ids := make([]string, 0, len(tasks))
	byID := make(map[string]*protocol.Task, len(tasks))
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
		byID[tasks[i].ID] = &tasks[i]
	}
	encodedIDs, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	repos, err := db.QueryContext(ctx, `SELECT task_id, path, worktree_path, branch, start_ref, start, is_reference
		FROM task_repos WHERE task_id IN (SELECT value FROM json_each(?)) ORDER BY position`, string(encodedIDs))
	if err != nil {
		return nil, err
	}
	defer repos.Close()
	for repos.Next() {
		var id string
		var repo protocol.TaskRepo
		var start sql.NullString
		if err := repos.Scan(&id, &repo.Path, &repo.WorktreePath, &repo.Branch, &repo.StartRef, &start, &repo.Reference); err != nil {
			return nil, err
		}
		repo.Start = readJSON(start, "null", "{", "task repository start")
		byID[id].Repos = append(byID[id].Repos, repo)
	}
	if err := repos.Err(); err != nil {
		return nil, err
	}
	edges, err := db.QueryContext(ctx, `SELECT task_id, depends_on FROM task_dependencies
		WHERE task_id IN (SELECT value FROM json_each(?)) ORDER BY rowid`, string(encodedIDs))
	if err != nil {
		return nil, err
	}
	defer edges.Close()
	for edges.Next() {
		var id, dependee string
		if err := edges.Scan(&id, &dependee); err != nil {
			return nil, err
		}
		byID[id].DependsOn = append(byID[id].DependsOn, dependee)
	}
	return tasks, edges.Err()
}

func (s *Store) Tasks(ctx context.Context, status protocol.TaskStatus) ([]protocol.Task, error) {
	// One read transaction keeps tasks and their project/dependency rows in the same snapshot.
	var tasks []protocol.Task
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if status == "" {
		tasks, err = selectTasks(ctx, tx, " ORDER BY updated_at DESC")
	} else {
		tasks, err = selectTasks(ctx, tx, " WHERE status = ? ORDER BY updated_at DESC", status)
	}
	if err != nil {
		return nil, err
	}
	return tasks, tx.Commit()
}

func (s *Store) SetTaskChatActivity(ctx context.Context, id, turn string, starting bool) (bool, error) {
	result, err := s.db.ExecContext(ctx, `WITH waiting AS (
		SELECT id, CASE WHEN ? THEN 0 WHEN status = 'running' THEN ? != 'running'
			WHEN status = 'pending' THEN ? IN ('idle', 'awaiting') ELSE 0 END AS value
		FROM tasks WHERE id = ? AND squad_id IS NULL
	)
	UPDATE tasks SET awaiting_input = waiting.value, updated_at = ?
	FROM waiting WHERE tasks.id = waiting.id AND tasks.awaiting_input != waiting.value`,
		starting, turn, turn, id, s.now())
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed != 0, err
}

var shortTaskID = regexp.MustCompile(`(?i)^[0-9a-f-]{4,36}$`)

func findTask(ctx context.Context, db queryer, id string) (protocol.Task, error) {
	exact, err := selectTasks(ctx, db, " WHERE id = ?", id)
	if err != nil {
		return protocol.Task{}, err
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if shortTaskID.MatchString(id) {
		matches, err := selectTasks(ctx, db, " WHERE id LIKE ? LIMIT 2", strings.ToLower(id)+"%")
		if err != nil {
			return protocol.Task{}, err
		}
		switch len(matches) {
		case 1:
			return matches[0], nil
		case 2:
			return protocol.Task{}, protocol.Reject("task-id-ambiguous", fmt.Sprintf("task id %q matches several tasks", id))
		}
	}
	return protocol.Task{}, protocol.Reject("task-not-found", "no task \""+id+"\"")
}

func (s *Store) Task(ctx context.Context, id string) (protocol.Task, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return protocol.Task{}, err
	}
	defer tx.Rollback()
	task, err := findTask(ctx, tx, id)
	if err != nil {
		return protocol.Task{}, err
	}
	return task, tx.Commit()
}

func (s *Store) TaskRedone(ctx context.Context, id string) (bool, error) {
	var redone bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE derived_from = ?)", id).Scan(&redone)
	return redone, err
}

type TaskRemoval struct {
	Source, SourceSnapshot, Images json.RawMessage
	Dependents                     []protocol.Task
}

// DeleteTask removes the task, its stopped conversations and its dependency edges together.
func (s *Store) DeleteTask(ctx context.Context, id string, stopped []string) (TaskRemoval, error) {
	var removed TaskRemoval
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		ids, err := conversationTree(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if !slices.Equal(ids, stopped) {
			return protocol.Reject("conversation-running", "the task's conversations changed while being stopped")
		}
		if err := deleteStoppedChats(ctx, tx, ids); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM squad_runs WHERE task_id = ?", id); err != nil {
			return err
		}
		var dependentIDs string
		if err := tx.QueryRowContext(ctx, `SELECT json_group_array(task_id) FROM task_dependencies
			WHERE depends_on = ?`, id).Scan(&dependentIDs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET auto_run = 0, updated_at = ?
			WHERE auto_run != 0 AND id IN (SELECT value FROM json_each(?))`, s.now(), dependentIDs); err != nil {
			return err
		}
		var source, snapshot, images sql.NullString
		if err := tx.QueryRowContext(ctx, "DELETE FROM tasks WHERE id = ? RETURNING source, source_snapshot, images", id).
			Scan(&source, &snapshot, &images); err != nil {
			return err
		}
		removed.Source = readJSON(source, "null", "{", "task source")
		removed.SourceSnapshot = readJSON(snapshot, "null", "{", "task source snapshot")
		removed.Images = readJSON(images, "[]", "[", "task images")
		removed.Dependents, err = selectTasks(ctx, tx, " WHERE id IN (SELECT value FROM json_each(?))", dependentIDs)
		return err
	})
	return removed, err
}

// SaveTask resolves related IDs and writes the task and its relations in one transaction.
func (s *Store) SaveTask(ctx context.Context, id string, create bool,
	edit func(*protocol.Task, func(string) (protocol.Task, error)) error) (protocol.Task, error) {
	return s.saveTask(ctx, id, create, edit, nil)
}

func (s *Store) saveTask(ctx context.Context, id string, create bool,
	edit func(*protocol.Task, func(string) (protocol.Task, error)) error, link func(*sql.Tx) error) (protocol.Task, error) {
	var task protocol.Task
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		resolve := func(id string) (protocol.Task, error) { return findTask(ctx, tx, id) }
		now := s.now()
		var err error
		if create {
			task = protocol.Task{ID: id, Status: protocol.Pending, CreatedAt: now, Launch: json.RawMessage("{}")}
		} else {
			task, err = resolve(id)
			if err != nil {
				return err
			}
		}
		oldRepos := make(map[string]bool, len(task.Repos))
		for _, repo := range task.Repos {
			oldRepos[repo.Path] = true
		}
		previousStatus := task.Status
		if err := edit(&task, resolve); err != nil {
			return err
		}
		if create {
			if len(task.Source) != 0 {
				var source protocol.TaskSource
				if err := json.Unmarshal(task.Source, &source); err != nil {
					return err
				}
				var duplicate bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE json_valid(source)
					AND json_extract(source,'$.provider') = ? AND json_extract(source,'$.instance') = ?
					AND json_extract(source,'$.key') = ?)`, source.Provider, source.Instance, source.Key).Scan(&duplicate); err != nil {
					return err
				}
				if duplicate {
					return protocol.Reject("source-already-imported", source.Key+" is already a task")
				}
			}
			if len(task.ChannelSource) != 0 {
				var source protocol.TaskChannelSource
				if err := json.Unmarshal(task.ChannelSource, &source); err != nil {
					return err
				}
				var active bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_requests
					WHERE id = ? AND conversation_id = ? AND channel_id = ? AND state = 'running')`,
					source.RequestID, source.ConversationID, source.ChannelID).Scan(&active); err != nil {
					return err
				}
				if !active {
					return protocol.Reject("channel-request-gone", "只能在处理当前提问时创建任务。")
				}
				var prior string
				err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE channel_source IS NOT NULL AND
					json_extract(channel_source, '$.channelId') = ? AND json_extract(channel_source, '$.tenant') = ? AND
					json_extract(channel_source, '$.place') = ? AND json_extract(channel_source, '$.messageId') = ?`,
					source.ChannelID, source.Tenant, source.Place, source.MessageID).Scan(&prior)
				if err == nil {
					task, err = resolve(prior)
					return err
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO tasks
				(id, title, status, details, agent, squad_id, images, source, source_snapshot, created_at, updated_at, channel_source)
				VALUES (?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), '[]'), NULLIF(?, ''), NULLIF(?, ''), ?, ?, NULLIF(?, ''))`,
				task.ID, task.Title, task.Status, task.Details, task.Agent, task.SquadID, string(task.Images), string(task.Source), string(task.SourceSnapshot),
				task.CreatedAt, now, string(task.ChannelSource))
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE tasks SET title = ?, slug = ?, details = ?,
				status = ?, agent = ?, squad_id = ?, launch = ?, plan = NULLIF(?, 'null'),
				auto_run = ?, abandon_reason = ?, awaiting_input = ?, images = COALESCE(NULLIF(?, ''), '[]'),
				attempts = NULLIF(?, ''), updated_at = ? WHERE id = ?`,
				task.Title, task.Slug, task.Details, task.Status, task.Agent, task.SquadID, string(task.Launch),
				string(task.Plan), task.AutoRun, task.AbandonReason, task.AwaitingInput, string(task.Images), string(task.Attempts), now, task.ID)
		}
		if err != nil {
			return err
		}
		if !create {
			if err := recordDashboardRunTransition(ctx, tx, previousStatus, task, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM task_repos WHERE task_id = ?", task.ID); err != nil {
			return err
		}
		for position, repo := range task.Repos {
			var start any
			if len(repo.Start) != 0 && string(repo.Start) != "null" {
				start = string(repo.Start)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_repos
				(task_id, position, path, worktree_path, branch, start_ref, start, is_reference)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				task.ID, position, repo.Path, repo.WorktreePath, repo.Branch, repo.StartRef, start, repo.Reference); err != nil {
				return err
			}
			if !oldRepos[repo.Path] {
				if _, err := tx.ExecContext(ctx, `INSERT INTO known_repos(path, used_at) VALUES (?, ?)
					ON CONFLICT(path) DO UPDATE SET used_at = excluded.used_at`, repo.Path, now); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM task_dependencies WHERE task_id = ?", task.ID); err != nil {
			return err
		}
		for _, edge := range task.DependsOn {
			if _, err := tx.ExecContext(ctx, "INSERT INTO task_dependencies(task_id, depends_on) VALUES (?, ?)", task.ID, edge); err != nil {
				return err
			}
		}
		if link != nil {
			if err := link(tx); err != nil {
				return err
			}
		}
		task, err = resolve(task.ID)
		return err
	})
	return task, err
}

func (s *Store) RecentProjects(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT path FROM known_repos ORDER BY used_at DESC LIMIT 50")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := make([]string, 0)
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (s *Store) ForgetProject(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM known_repos WHERE path = ?", path)
	return err
}

func (s *Store) RememberProject(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO known_repos(path, used_at) VALUES (?, ?)
		ON CONFLICT(path) DO UPDATE SET used_at = excluded.used_at`, path, s.now())
	return err
}
