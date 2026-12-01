package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"helico/internal/protocol"
)

const (
	MaxTodoGroups = 50
	MaxTodoItems  = 30
)

type TodoItem struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Owner     string `json:"owner"`
	Done      bool   `json:"done"`
	CreatedAt int64  `json:"createdAt"`
	DoneAt    *int64 `json:"doneAt"`
}

type TodoGroup struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Note      *string    `json:"note"`
	Items     []TodoItem `json:"items"`
	CreatedAt int64      `json:"createdAt"`
	UpdatedAt int64      `json:"updatedAt"`
}

type ConversationTodos struct {
	ConversationID string      `json:"conversationId"`
	Groups         []TodoGroup `json:"groups"`
}

type TodoChange struct {
	Action  string
	GroupID *string
	ItemID  *string
	Title   string
	Note    *string
	SetNote bool
	Items   []TodoItem
	Text    string
	Done    bool
}

type todoQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func conversationTodos(ctx context.Context, query todoQuery, id string) ([]TodoGroup, error) {
	var data sql.NullString
	err := query.QueryRowContext(ctx, `SELECT ct.groups FROM conversations c
		LEFT JOIN conversation_todos ct ON ct.conversation_id = c.id WHERE c.id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, protocol.Reject("conversation-not-found", "no conversation "+id)
	}
	if err != nil {
		return nil, err
	}
	groups := []TodoGroup{}
	if data.Valid {
		err = json.Unmarshal([]byte(data.String), &groups)
	}
	return groups, err
}

func (s *Store) Todos(ctx context.Context, id string) ([]TodoGroup, error) {
	return conversationTodos(ctx, s.db, id)
}

func (s *Store) OpenTodos(ctx context.Context) ([]ConversationTodos, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ct.conversation_id, ct.groups FROM conversation_todos ct
		JOIN conversations c ON c.id = ct.conversation_id
		WHERE EXISTS (SELECT 1 FROM json_each(ct.groups) AS g, json_each(g.value, '$.items') AS i
			WHERE json_extract(i.value, '$.done') = 0)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := []ConversationTodos{}
	for rows.Next() {
		var entry ConversationTodos
		var groups string
		if err := rows.Scan(&entry.ConversationID, &groups); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(groups), &entry.Groups); err != nil {
			return nil, err
		}
		open = append(open, entry)
	}
	return open, rows.Err()
}

func (s *Store) ChangeTodos(ctx context.Context, id string, change TodoChange) ([]TodoGroup, error) {
	var groups []TodoGroup
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var err error
		groups, err = conversationTodos(ctx, tx, id)
		if err != nil {
			return err
		}
		groups, err = applyTodoChange(groups, change, s.now())
		if err != nil {
			return err
		}
		if len(groups) == 0 {
			_, err := tx.ExecContext(ctx, "DELETE FROM conversation_todos WHERE conversation_id = ?", id)
			return err
		}
		data, err := json.Marshal(groups)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO conversation_todos(conversation_id, groups) VALUES (?, ?)
			ON CONFLICT(conversation_id) DO UPDATE SET groups = excluded.groups`, id, string(data))
		return err
	})
	return groups, err
}

func applyTodoChange(groups []TodoGroup, change TodoChange, at int64) ([]TodoGroup, error) {
	groupIndex := -1
	if change.GroupID != nil {
		groupIndex = slices.IndexFunc(groups, func(group TodoGroup) bool { return group.ID == *change.GroupID })
		if groupIndex < 0 {
			return nil, protocol.Reject("todo-not-found", "no to-do group "+*change.GroupID)
		}
	}
	if change.Action == "add" {
		return addTodoItems(groups, groupIndex, change, at)
	}
	if groupIndex < 0 {
		return nil, protocol.Reject("invalid-params", "groupId is required")
	}

	group := &groups[groupIndex]
	itemIndex := -1
	if change.ItemID != nil {
		itemIndex = slices.IndexFunc(group.Items, func(item TodoItem) bool { return item.ID == *change.ItemID })
		if itemIndex < 0 {
			return nil, protocol.Reject("todo-not-found", "no to-do item "+*change.ItemID)
		}
	}

	group.UpdatedAt = at
	switch change.Action {
	case "check":
		for index := range group.Items {
			if itemIndex >= 0 && index != itemIndex {
				continue
			}
			item := &group.Items[index]
			if !change.Done {
				item.DoneAt = nil
			} else if !item.Done {
				item.DoneAt = &at
			}
			item.Done = change.Done
		}
	case "edit":
		if itemIndex < 0 {
			group.Title = protocol.ClipText(change.Text, 120)
		} else {
			group.Items[itemIndex].Text = change.Text
		}
	case "remove":
		if itemIndex < 0 || len(group.Items) == 1 {
			return slices.Delete(groups, groupIndex, groupIndex+1), nil
		}
		group.Items = slices.Delete(group.Items, itemIndex, itemIndex+1)
	default:
		return nil, protocol.Reject("invalid-params", "unknown to-do action")
	}
	return groups, nil
}

func addTodoItems(groups []TodoGroup, groupIndex int, change TodoChange, at int64) ([]TodoGroup, error) {
	if change.GroupID == nil {
		groupIndex = slices.IndexFunc(groups, func(group TodoGroup) bool {
			if todoKey(group.Title) != todoKey(change.Title) {
				return false
			}
			return len(group.Items) == 0 || slices.ContainsFunc(group.Items, func(item TodoItem) bool { return !item.Done })
		})
	}
	if groupIndex < 0 {
		if len(groups) >= MaxTodoGroups {
			return nil, protocol.Reject("todo-full", fmt.Sprintf("a conversation holds at most %d groups", MaxTodoGroups))
		}
		groupIndex = len(groups)
		groups = append(groups, TodoGroup{ID: uuid.NewString(), Title: change.Title, Items: []TodoItem{}, CreatedAt: at})
	}
	group := &groups[groupIndex]
	seen := make(map[string]bool, len(group.Items)+len(change.Items))
	for _, item := range group.Items {
		seen[todoKey(item.Text)] = true
	}
	for _, item := range change.Items {
		key := todoKey(item.Text)
		if seen[key] {
			continue
		}
		if len(group.Items) >= MaxTodoItems {
			return nil, protocol.Reject("todo-full", fmt.Sprintf("a group holds at most %d items", MaxTodoItems))
		}
		seen[key] = true
		item.ID, item.CreatedAt = uuid.NewString(), at
		group.Items = append(group.Items, item)
	}
	if change.SetNote {
		group.Note = change.Note
	}
	group.UpdatedAt = at
	return groups, nil
}

func todoKey(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
