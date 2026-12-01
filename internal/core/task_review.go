package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) performTaskOperation(ctx context.Context, id, method string, raw map[string]json.RawMessage) (protocol.Task, error) {
	return s.performTaskOperationWithMode(ctx, id, method, raw, false)
}

func (s *Server) performTaskOperationWithMode(ctx context.Context, id, method string, raw map[string]json.RawMessage, unattended bool) (protocol.Task, error) {
	reason := "run-in-progress"
	if method == "tasks.submit" {
		reason = "check-running"
	}
	task, done, err := s.beginTaskOperation(ctx, id, reason)
	if err != nil {
		return task, err
	}
	defer done()
	return s.runTaskOperation(ctx, task, method, raw, unattended)
}

func (s *Server) beginTaskOperation(ctx context.Context, id, reason string) (protocol.Task, func(), error) {
	s.taskWrites.Lock()
	defer s.taskWrites.Unlock()
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return task, nil, err
	}
	if active := s.taskOperations[task.ID]; active != "" {
		return task, nil, protocol.Reject(active, active)
	}
	s.taskOperations[task.ID] = reason
	return task, func() {
		s.taskWrites.Lock()
		delete(s.taskOperations, task.ID)
		s.taskWrites.Unlock()
	}, nil
}

func (s *Server) runTaskOperation(ctx context.Context, task protocol.Task, method string, raw map[string]json.RawMessage, unattended bool) (protocol.Task, error) {
	// A queued workspace command belongs to the task and may outlive the caller's window.
	if journal, err := readTaskRedo(s.taskRedoFile(task.ID)); !errors.Is(err, os.ErrNotExist) {
		if err == nil && journal.TaskID == task.ID {
			err = s.recoverTaskRedo(s.ctx, journal)
		}
		if err != nil || journal.TaskID != task.ID {
			return task, protocol.Reject("worktree-failed", "the previous redo could not restore this task's worktrees")
		}
		var err error
		task, err = s.db.Task(ctx, task.ID)
		if err != nil {
			return task, err
		}
	}
	switch method {
	case "tasks.start":
		if task.SquadID != nil {
			if unattended {
				return task, protocol.Reject("squad-schedule-unsupported", "团队任务不支持预约启动")
			}
			return s.startSquadTask(s.ctx, task, raw, false)
		}
		return s.startTaskChat(s.ctx, task, raw, unattended, nil)
	case "squads.start":
		return s.startSquadTask(s.ctx, task, raw, true)
	case "tasks.resumeChat":
		if task.SquadID != nil && task.Status != protocol.Pending {
			_, err := s.resumeSquadTask(s.ctx, task)
			if err != nil {
				return task, err
			}
			return s.db.Task(s.ctx, task.ID)
		}
		return s.resumeTaskChat(s.ctx, task, raw, nil, false)
	case "tasks.handoff":
		input, err := parseChatHandoff(raw, false)
		if err != nil {
			return task, err
		}
		return s.resumeTaskChat(s.ctx, task, raw, &input, false)
	case "pullRequests.handoff":
		return s.handoffPullRequest(s.ctx, task, raw)
	case "tasks.savePlan":
		return s.saveTaskPlan(s.ctx, task, raw)
	case "tasks.cancel":
		return s.cancelTask(s.ctx, task, raw["reason"])
	case "tasks.reopen":
		return s.reopenTask(s.ctx, task)
	case "tasks.redo":
		return s.redoTask(s.ctx, task, raw["reason"])
	case "tasks.delete":
		return task, s.deleteTask(s.ctx, task)
	default:
		return s.submitTask(s.ctx, task)
	}
}

func (s *Server) checkTaskSubmission(ctx context.Context, task protocol.Task) (store.Conversation, error) {
	if task.Status != protocol.Running {
		return store.Conversation{}, protocol.Reject("not-running", "not-running")
	}
	if task.ConversationID == nil {
		return store.Conversation{}, protocol.Reject("not-chat", "not-chat")
	}
	if task.SquadID != nil {
		return store.Conversation{}, protocol.Reject("squad-busy", "由团队队长提交验收")
	}
	conversation, err := s.db.Conversation(ctx, *task.ConversationID)
	if err != nil || conversation.SessionID == nil {
		return conversation, err
	}
	if _, err := s.readyDaemon(ctx); err != nil {
		return conversation, err
	}
	conversation, err = s.db.Conversation(ctx, conversation.ID)
	if err != nil {
		return conversation, err
	}
	conversation = s.conversationView(conversation)
	if conversation.Chat != nil && conversation.Chat.Turn != "idle" {
		return conversation, protocol.Reject("agent-working", "agent-working")
	}
	return conversation, nil
}

func (s *Server) submitTask(ctx context.Context, task protocol.Task) (protocol.Task, error) {
	conversation, err := s.checkTaskSubmission(ctx, task)
	if err != nil {
		return task, err
	}
	work := []projectCommandWork{}
	for _, repo := range task.Repos {
		top := git.Root(ctx, repo.Path)
		info, err := s.projectConfig(top)
		if err != nil {
			return task, err
		}
		if info == nil {
			continue
		}
		if !info.Trusted {
			return task, protocol.Reject("project-config-untrusted", info.Path)
		}
		if info.Config.Check != nil {
			checkout := repo.Path
			if repo.WorktreePath != nil {
				checkout = *repo.WorktreePath
			}
			work = append(work, projectCommandWork{top, checkout, info.Config})
		}
	}
	if len(work) > 0 {
		conn, err := s.readyDaemon(ctx)
		if err != nil {
			return task, err
		}
		failures := s.runProjectWork(ctx, conn, conversation.ID, "check", work)
		conversation, err = s.checkTaskSubmission(ctx, task)
		if err != nil {
			return task, err
		}
		if len(failures) > 0 {
			if conversation.SessionID != nil {
				if current, found := s.chatSessions.Load(*conversation.SessionID); found {
					stage := current.(*chatSession)
					message := "提交验收前运行项目配置的检查，没有通过，任务没有提交：\n\n" + strings.Join(failures, "\n\n") + "\n\n请修复后告诉我，我会再提交。"
					stage.mu.Lock()
					err = s.sendChatTurn(ctx, conn, stage, conversation, message, "")
					stage.mu.Unlock()
					if err != nil {
						return task, err
					}
					s.broadcastConversation(ctx, conversation.ID)
				}
			}
			return task, protocol.Reject("check-failed", "check-failed")
		}
	}
	task, err = s.db.SaveTask(ctx, task.ID, false, func(current *protocol.Task, _ func(string) (protocol.Task, error)) error {
		if current.Status != protocol.Running {
			return protocol.Reject("not-running", "not-running")
		}
		current.Status, current.AwaitingInput = protocol.Review, false
		return nil
	})
	if err == nil {
		s.taskChanged(task)
	}
	return task, err
}
