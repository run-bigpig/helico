package core

import (
	"context"
	"encoding/json"
	"strings"

	"helico/internal/store"
)

func (s *Server) todoCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "todos.list" {
		input, err := parseConversationQuery(raw, false)
		if err != nil {
			return nil, err
		}
		return s.db.Todos(ctx, input.ID)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	if method == "todos.open" {
		return s.db.OpenTodos(ctx)
	}
	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	action := strings.TrimPrefix(method, "todos.")
	change := parseTodoChange(action, fields, &issues)
	if err := issues.err(); err != nil {
		return nil, err
	}
	s.todoWrites.Lock()
	defer s.todoWrites.Unlock()
	groups, err := s.db.ChangeTodos(ctx, id, change)
	if err != nil {
		return nil, err
	}
	s.broadcast("todos.changed", store.ConversationTodos{ConversationID: id, Groups: groups})
	return groups, nil
}

func parseTodoChange(action string, fields map[string]json.RawMessage, issues *taskParamIssues) store.TodoChange {
	change := store.TodoChange{Action: action}
	if action == "add" {
		if title := issues.text(fields["title"], []any{"title"}, 1, 120, true); title != nil {
			change.Title = *title
		}
		if note := fields["note"]; len(note) > 0 {
			change.SetNote = true
			if string(note) != "null" {
				change.Note = issues.text(note, []any{"note"}, 0, 120, true)
			}
		}
		if groupID := fields["groupId"]; len(groupID) > 0 {
			change.GroupID = issues.text(groupID, []any{"groupId"}, 0, 0, false)
		}
		issues.array(fields["items"], "items", 1, store.MaxTodoItems, func(raw json.RawMessage, index int) {
			item := issues.object(raw, []any{"items", index})
			if item == nil {
				return
			}
			text := issues.text(item["text"], []any{"items", index, "text"}, 1, 500, true)
			owner := "user"
			if value := item["owner"]; len(value) > 0 {
				owner = issues.enum(value, []any{"items", index, "owner"}, []string{"user", "agent"})
			}
			if text != nil {
				change.Items = append(change.Items, store.TodoItem{Text: *text, Owner: owner})
			}
		})
		return change
	}
	change.GroupID = issues.text(fields["groupId"], []any{"groupId"}, 0, 0, false)
	if value := fields["itemId"]; len(value) > 0 {
		change.ItemID = issues.text(value, []any{"itemId"}, 0, 0, false)
	}
	switch action {
	case "check":
		if done := issues.boolean(fields["done"], []any{"done"}); done != nil {
			change.Done = *done
		}
	case "edit":
		if text := issues.text(fields["text"], []any{"text"}, 1, 500, true); text != nil {
			change.Text = *text
		}
	}
	return change
}
