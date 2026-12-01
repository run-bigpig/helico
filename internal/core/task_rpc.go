package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

func (s *Server) taskCall(ctx context.Context, method string, raw map[string]json.RawMessage) (any, error) {
	switch method {
	case "tasks.list":
		status, err := parseTaskStatus(raw["status"])
		if err != nil {
			return nil, err
		}
		return s.db.Tasks(ctx, status)
	case "tasks.get", "tasks.startOptions", "tasks.branches":
		id, err := parseTaskID(raw["id"])
		if err != nil {
			return nil, err
		}
		task, err := s.db.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		switch method {
		case "tasks.startOptions":
			return s.taskStartOptions(ctx, task)
		case "tasks.branches":
			return taskBranches(ctx, task), nil
		default:
			return task, nil
		}
	}

	var err error
	var id string
	var input taskFields
	var moveStatus protocol.TaskStatus
	switch method {
	case "tasks.create", "tasks.update":
		input, err = parseTaskFields(raw, method == "tasks.create")
		if err != nil {
			return nil, err
		}
		id = input.ID
		if method == "tasks.create" {
			id = uuid.NewString()
		}
	case "tasks.move", "tasks.cancel":
		var issues taskParamIssues
		value := issues.text(raw["id"], []any{"id"}, 1, 0, false)
		if method == "tasks.move" {
			moveStatus = protocol.TaskStatus(issues.enum(raw["status"], []any{"status"}, taskStatusParams))
		} else {
			issues.taskReason(raw["reason"])
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		id = *value
	case "tasks.reopen", "tasks.delete":
		id, err = parseTaskID(raw["id"])
		if err != nil {
			return nil, err
		}
	default:
		if json.Unmarshal(raw["id"], &id) != nil || id == "" {
			return nil, invalid("id must be a nonempty string")
		}
	}
	switch method {
	case "tasks.changes", "tasks.diff":
		return s.taskChangesCall(ctx, id, method, raw)
	case "tasks.start", "tasks.resumeChat", "tasks.submit", "tasks.savePlan", "tasks.cancel", "tasks.reopen", "tasks.redo", "tasks.handoff":
		return s.performTaskOperation(ctx, id, method, raw)
	case "tasks.delete":
		_, err := s.performTaskOperation(ctx, id, method, raw)
		return terminalOK, err
	case "tasks.addImages", "tasks.updateImage", "tasks.removeImage":
		return s.taskImagesCall(ctx, id, method, raw)
	}

	if method == "tasks.move" {
		s.agentDelegation.mu.Lock()
		defer s.agentDelegation.mu.Unlock()
	}
	s.taskWrites.Lock()
	defer s.taskWrites.Unlock()
	var task protocol.Task
	if method == "tasks.move" || method != "tasks.create" && len(s.taskOperations) > 0 {
		task, err = s.db.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		if reason := s.taskOperations[task.ID]; reason != "" {
			return nil, protocol.Reject(reason, reason)
		}
		id = task.ID
	}
	switch method {
	case "tasks.create", "tasks.update":
		task, err = s.saveTask(ctx, id, method == "tasks.create", input)
	case "tasks.move":
		if moveStatus != protocol.Done || task.Status == protocol.Done || task.Status == protocol.Abandoned {
			return nil, protocol.Reject("invalid-transition", fmt.Sprintf("cannot move task from %s to %s", task.Status, moveStatus))
		}
		if task.ConversationID != nil && task.SquadID == nil {
			delegation, err := s.db.ConversationDelegation(ctx, *task.ConversationID)
			if err != nil {
				return nil, err
			}
			if delegation != nil && delegation.Open > 0 {
				return nil, protocol.Reject("agent-call-writing", "请先等待委派工作结束")
			}
		}
		task, err = s.db.SaveTask(ctx, id, false, func(task *protocol.Task, _ func(string) (protocol.Task, error)) error {
			if task.Status == protocol.Done || task.Status == protocol.Abandoned {
				return protocol.Reject("invalid-transition", fmt.Sprintf("cannot move task from %s to %s", task.Status, moveStatus))
			}
			if task.SquadID != nil {
				run, err := s.latestSquadRun(ctx, task.ID)
				if err != nil {
					return err
				}
				if run != nil && (run.State == "running" || run.StopPending || slices.ContainsFunc(run.Works, squadWorkActive)) {
					return protocol.Reject("squad-busy", "团队正在运行")
				}
			}
			task.Status, task.AutoRun = moveStatus, false
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	s.taskChanged(task)
	return task, nil
}
