package core

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"helico/internal/agents/claude"
)

type claudeTodo struct {
	Content    string  `json:"content"`
	Status     string  `json:"status"`
	ActiveForm *string `json:"activeForm"`
}

type claudeTask struct {
	ID         json.RawMessage
	TaskID     json.RawMessage
	Subject    string
	Status     string
	ActiveForm string
}

type claudeTaskCall struct {
	name  string
	input claudeTask
}

type claudeChecklist struct {
	order []string
	todos map[string]claudeTodo
	calls map[string]claudeTaskCall
}

func (list *claudeChecklist) put(id string, task claudeTask) {
	if _, found := list.todos[id]; !found {
		list.order = append(list.order, id)
	}
	entry := list.todos[id]
	if subject := strings.TrimSpace(task.Subject); subject != "" {
		entry.Content = subject
	}
	if entry.Content == "" {
		entry.Content = id
	}
	if task.Status != "" {
		entry.Status = task.Status
	}
	switch entry.Status {
	case "in_progress", "completed":
	default:
		entry.Status = "pending"
	}
	if active := strings.TrimSpace(task.ActiveForm); active != "" {
		entry.ActiveForm = optionalText(active)
	}
	list.todos[id] = entry
}

func (c *chatDriver) claudeChecklistCall(block claude.Block, at int64) (bool, []chatItem) {
	list := &c.claude.checklist
	switch block.Name {
	case "TaskCreate", "TaskUpdate", "TaskList", "TaskGet":
		var params claudeTask
		_ = json.Unmarshal(block.Input, &params)
		list.calls[block.ID] = claudeTaskCall{name: block.Name, input: params}
		return true, nil
	case "TodoWrite":
		var input struct{ Todos []claudeTodo }
		if json.Unmarshal(block.Input, &input) != nil {
			return true, nil
		}
		clear(list.todos)
		list.order = list.order[:0]
		for _, todo := range input.Todos {
			if !slices.Contains([]string{"pending", "in_progress", "completed"}, todo.Status) {
				todo.Status = "pending"
			}
			id := strconv.Itoa(len(list.order))
			list.order = append(list.order, id)
			list.todos[id] = todo
		}
		return true, c.claudeChecklistItems(at)
	}
	return false, nil
}

func (c *chatDriver) claudeChecklistResult(block claude.Block, raw json.RawMessage, at int64) []chatItem {
	list := &c.claude.checklist
	call, found := list.calls[block.ToolUseID]
	if !found {
		return nil
	}
	delete(list.calls, block.ToolUseID)
	if block.Error {
		return nil
	}
	var result struct {
		Task  claudeTask
		Tasks []claudeTask
	}
	_ = json.Unmarshal(raw, &result)
	switch {
	case result.Tasks != nil:
		before := list.todos
		list.todos = make(map[string]claudeTodo, len(result.Tasks))
		list.order = list.order[:0]
		for _, task := range result.Tasks {
			if id := claudeTaskID(task.ID); id != "" {
				// A listing omits the wording shown while the task is in progress.
				previous := before[id]
				list.put(id, task)
				entry := list.todos[id]
				if entry.ActiveForm == nil {
					entry.ActiveForm = previous.ActiveForm
				}
				if task.Subject == "" && previous.Content != "" {
					entry.Content = previous.Content
				}
				if task.Status == "" && previous.Status != "" {
					entry.Status = previous.Status
				}
				list.todos[id] = entry
			}
		}
	case call.name == "TaskCreate":
		id := claudeTaskID(result.Task.ID)
		if id == "" {
			id = block.ToolUseID
		}
		list.put(id, call.input)
		list.put(id, result.Task)
	case call.name == "TaskUpdate":
		if id := claudeTaskID(call.input.TaskID); id != "" {
			list.put(id, call.input)
		}
	}
	return c.claudeChecklistItems(at)
}

func claudeTaskID(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		return name
	}
	var id json.Number
	if json.Unmarshal(raw, &id) == nil {
		return id.String()
	}
	return ""
}

func (c *chatDriver) claudeChecklistItems(at int64) []chatItem {
	list := &c.claude.checklist
	todos := make([]claudeTodo, 0, len(list.order))
	for _, id := range list.order {
		todos = append(todos, list.todos[id])
	}
	state := c.optionsState(at)
	if string(encodeJSON(state["todos"])) == string(encodeJSON(todos)) {
		return nil
	}
	state["todos"] = todos
	items := []chatItem{c.put("state", at, state)}
	if c.turnRef != "" {
		items = append(items, c.put("todos:"+c.turnRef, at, chatItem{"kind": "todos", "todos": todos}))
	}
	return items
}
