package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"helico/internal/protocol"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

type SourceTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (target SourceTarget) Key() string { return target.Kind + ":" + target.ID }

type SourceUpdateOwner struct {
	Target         SourceTarget
	Source         protocol.TaskSource
	Snapshot       *protocol.SourceSnapshot
	Active         bool
	Generation     string
	ConversationID *string
	SendBlocker    *string
}

type SourceItem struct {
	ID           string                    `json:"id"`
	Source       protocol.TaskSource       `json:"source"`
	Binding      string                    `json:"binding"`
	Snapshot     *protocol.SourceSnapshot  `json:"snapshot"`
	Checkpoint   *plugin.CommentCheckpoint `json:"checkpoint"`
	Continuation *string                   `json:"continuation"`
	RefreshedAt  *int64                    `json:"refreshedAt"`
	AttemptedAt  int64                     `json:"attemptedAt"`
	Failures     int                       `json:"failures"`
	RetryAt      int64                     `json:"retryAt"`
	Blocked      bool                      `json:"blocked"`
	Problem      *string                   `json:"problem"`
}

type SourceTargetRecord struct {
	Target     SourceTarget              `json:"target"`
	ItemID     string                    `json:"itemId"`
	Watching   bool                      `json:"watching"`
	Baseline   *plugin.CommentCheckpoint `json:"baseline"`
	Seen       int64                     `json:"seen"`
	Generation string                    `json:"generation"`
}

type StoredSourceComment struct {
	plugin.Comment
	Sequence int64 `json:"sequence"`
}

type SourceDeliveryInfo struct {
	ID             string       `json:"id"`
	RequestID      string       `json:"requestId"`
	Target         SourceTarget `json:"target"`
	Generation     string       `json:"generation,omitempty"`
	ConversationID string       `json:"conversationId"`
	Ref            string       `json:"ref"`
	CommentIDs     []string     `json:"commentIds"`
	ImageIDs       []string     `json:"imageIds,omitempty"`
	State          string       `json:"state"`
	Error          *string      `json:"error"`
	CreatedAt      int64        `json:"createdAt"`
}

type SourceDelivery struct {
	SourceDeliveryInfo
	Text        string `json:"text"`
	NativeQueue bool   `json:"nativeQueue,omitempty"`
}

func (s *Store) SourceUpdateOwners(ctx context.Context, target *SourceTarget) ([]SourceUpdateOwner, error) {
	query := `
		SELECT 'task', id, source, source_snapshot, status,
			(SELECT id FROM conversations WHERE task_id = tasks.id ORDER BY created_at DESC LIMIT 1),
			CASE WHEN json_valid(attempts) THEN COALESCE(json_array_length(attempts), 0) ELSE 0 END
		FROM tasks WHERE json_valid(source)
			AND (?1 IS NULL OR (?1 = 'task' AND id = ?2))
		UNION ALL
		SELECT 'conversation', id, source, NULL, CASE
			WHEN archived_at IS NOT NULL THEN 'archived'
			WHEN EXISTS(SELECT 1 FROM conversation_stages WHERE conversation_id = conversations.id) THEN 'active'
			ELSE 'preparing' END, id, 0
		FROM conversations WHERE task_id IS NULL AND json_valid(source)
			AND (?1 IS NULL OR (?1 = 'conversation' AND id = ?2))`
	var kind, id any
	if target != nil {
		kind, id = target.Kind, target.ID
	}
	rows, err := s.db.QueryContext(ctx, query, kind, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SourceUpdateOwner{}
	for rows.Next() {
		var owner SourceUpdateOwner
		var status, rawSource string
		var rawSnapshot sql.NullString
		var attempts int
		if err := rows.Scan(&owner.Target.Kind, &owner.Target.ID, &rawSource, &rawSnapshot, &status, &owner.ConversationID, &attempts); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(rawSource), &owner.Source) != nil || owner.Source.Provider == "" ||
			owner.Source.Instance == "" || owner.Source.Key == "" {
			continue
		}
		if rawSnapshot.Valid {
			_ = json.Unmarshal([]byte(rawSnapshot.String), &owner.Snapshot)
		}
		blocker := ""
		if owner.Target.Kind == "task" {
			owner.Generation = strconv.Itoa(attempts)
			owner.Active = status != string(protocol.Done) && status != string(protocol.Abandoned)
			if owner.ConversationID == nil {
				blocker = "任务还没有会话，下次启动时读取最新原文"
			} else if !owner.Active || status == string(protocol.Review) {
				blocker = "请先通过原有入口继续任务"
			}
		} else {
			owner.Active = status == "active"
			if status == "archived" {
				blocker = "请先取消归档"
			} else if status == "preparing" {
				blocker = "问题仍在准备中"
			}
		}
		if blocker != "" {
			owner.SendBlocker = &blocker
		}
		result = append(result, owner)
	}
	return result, rows.Err()
}

func readSourceRow[T any](row *sql.Row) (*T, error) {
	var value T
	var raw string
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func (s *Store) SourceItem(ctx context.Context, id string) (*SourceItem, error) {
	return readSourceRow[SourceItem](s.db.QueryRowContext(ctx, "SELECT data FROM source_items WHERE id = ?", id))
}

func (s *Store) SourceTarget(ctx context.Context, target SourceTarget) (*SourceTargetRecord, error) {
	return readSourceRow[SourceTargetRecord](s.db.QueryRowContext(ctx, "SELECT data FROM source_targets WHERE id = ?", target.Key()))
}

func (s *Store) SourceTargetsForItem(ctx context.Context, id string) ([]SourceTargetRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM source_targets WHERE json_extract(data, '$.itemId') = ?", id)
	if err != nil {
		return nil, err
	}
	return readJSONRows[SourceTargetRecord](rows)
}

func readJSONRows[T any](rows *sql.Rows) ([]T, error) {
	defer rows.Close()
	result := []T{}
	for rows.Next() {
		var raw string
		var entry T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

func (s *Store) SourceDeliveries(ctx context.Context, target SourceTarget) ([]SourceDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM source_deliveries
		WHERE json_extract(data, '$.target.kind') = ? AND json_extract(data, '$.target.id') = ? ORDER BY rowid`, target.Kind, target.ID)
	if err != nil {
		return nil, err
	}
	return readJSONRows[SourceDelivery](rows)
}

func (s *Store) SourceDeliveryRequest(ctx context.Context, requestID string) (*SourceDelivery, error) {
	return readSourceRow[SourceDelivery](s.db.QueryRowContext(ctx,
		"SELECT data FROM source_deliveries WHERE json_extract(data, '$.requestId') = ? ORDER BY rowid LIMIT 1", requestID))
}

func (s *Store) QueuedSourceDeliveries(ctx context.Context) ([]SourceDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM source_deliveries
		WHERE json_extract(data, '$.state') = 'queued' AND json_extract(data, '$.nativeQueue') = 1 ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	return readJSONRows[SourceDelivery](rows)
}

func (s *Store) SaveSourceDelivery(ctx context.Context, delivery SourceDelivery) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := saveSourceValue(ctx, tx, "source_deliveries", delivery.ID, delivery); err != nil {
			return err
		}
		for _, id := range delivery.CommentIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO source_delivery_comments(delivery_id, comment_id)
				VALUES (?, ?) ON CONFLICT DO NOTHING`, delivery.ID, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SourceComments(ctx context.Context, itemID string) ([]StoredSourceComment, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT sequence, data FROM source_comments WHERE item_id = ? ORDER BY sequence", itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []StoredSourceComment{}
	for rows.Next() {
		var raw string
		var entry StoredSourceComment
		if err := rows.Scan(&entry.Sequence, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &entry.Comment); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

type sourceWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func saveSourceValue(ctx context.Context, db sourceWriter, table, key string, entry any) error {
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	query := fmt.Sprintf("INSERT INTO %s(id, data) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", table)
	_, err = db.ExecContext(ctx, query, key, string(body))
	return err
}

func (s *Store) SaveSourceTarget(ctx context.Context, target SourceTargetRecord) error {
	return saveSourceValue(ctx, s.db, "source_targets", target.Target.Key(), target)
}

func (s *Store) SaveSourcePage(ctx context.Context, item SourceItem, comments []plugin.Comment, targets []SourceTargetRecord) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if err := saveSourceValue(ctx, tx, "source_items", item.ID, item); err != nil {
			return err
		}
		for _, comment := range comments {
			body, err := json.Marshal(comment)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO source_comments(item_id, external_id, data) VALUES (?, ?, ?)
				ON CONFLICT(item_id, external_id) DO UPDATE SET data=excluded.data`, item.ID, comment.ID, string(body)); err != nil {
				return err
			}
		}
		for _, target := range targets {
			if err := saveSourceValue(ctx, tx, "source_targets", target.Target.Key(), target); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ApplyWatchedSourceSnapshot(ctx context.Context, taskID string, source protocol.TaskSource, snapshot protocol.SourceSnapshot) (*protocol.Task, error) {
	body, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	var result *protocol.Task
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		task, err := findTask(ctx, tx, taskID)
		if err != nil {
			var problem *protocol.RPCError
			if errors.As(err, &problem) && problem.Data != nil && problem.Data.Reason == "task-not-found" {
				return nil
			}
			return err
		}
		if task.Status == protocol.Done || task.Status == protocol.Abandoned {
			return nil
		}
		var currentSource protocol.TaskSource
		if json.Unmarshal(task.Source, &currentSource) != nil || currentSource.Provider != source.Provider ||
			currentSource.Instance != source.Instance || currentSource.Key != source.Key {
			return nil
		}
		var previous *protocol.SourceSnapshot
		if json.Unmarshal(task.SourceSnapshot, &previous) == nil && previous != nil &&
			(previous.FetchedAt > snapshot.FetchedAt ||
				(previous.Markdown == snapshot.Markdown && previous.InlineMarkdown == snapshot.InlineMarkdown)) {
			return nil
		}
		task.SourceSnapshot, task.UpdatedAt = body, s.now()
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET source_snapshot = ?, updated_at = ? WHERE id = ?",
			string(body), task.UpdatedAt, task.ID); err != nil {
			return err
		}
		result = &task
		return nil
	})
	return result, err
}
