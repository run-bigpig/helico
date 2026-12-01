package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type scheduleController struct {
	wake              chan struct{}
	done              chan struct{}
	mu                sync.Mutex
	manual            sync.WaitGroup
	announceMu        sync.Mutex
	routineAnnounceMu sync.Mutex
}

func (controller *scheduleController) wait() {
	controller.mu.Lock()
	schedulesDone := controller.done
	controller.mu.Unlock()
	if schedulesDone != nil {
		<-schedulesDone
	}
	controller.manual.Wait()
}

type scheduledTarget struct {
	Kind              string            `json:"kind"`
	TaskID            string            `json:"taskId,omitempty"`
	RoutineID         string            `json:"routineId,omitempty"`
	AfterDependencies bool              `json:"afterDependencies,omitempty"`
	ConversationID    string            `json:"conversationId,omitempty"`
	Text              *string           `json:"text,omitempty"`
	Images            []string          `json:"images,omitzero"`
	References        []json.RawMessage `json:"references,omitempty"`
	Plan              string            `json:"plan,omitempty"`
	StageID           string            `json:"stageId,omitempty"`
	ItemID            string            `json:"itemId,omitempty"`
	SwitchedTo        string            `json:"switchedTo,omitempty"`
	Resumes           json.RawMessage   `json:"resumes,omitempty"`
}

func scheduleTarget(run store.ScheduledRun) scheduledTarget {
	var target scheduledTarget
	_ = json.Unmarshal(run.Target, &target)
	return target
}

func scheduleUUID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

func (s *Server) scheduleCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "schedules.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.db.ScheduleList(ctx)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	switch method {
	case "schedules.create":
		target, notBefore, err := parseScheduledRequest(fields)
		if err != nil {
			return nil, err
		}
		var originalText string
		if len(target.References) > 0 {
			targetFields, _ := object(fields["target"])
			_ = json.Unmarshal(targetFields["text"], &originalText)
		}
		return s.createScheduledRun(ctx, target, notBefore, originalText)
	case "schedules.reorder":
		var ids []string
		issues.array(fields["ids"], "ids", 0, 500, func(raw json.RawMessage, index int) {
			ids = append(ids, issues.format(raw, []any{"ids", index}, taskParamUUID, "uuid"))
		})
		if err := issues.err(); err != nil {
			return nil, err
		}
		if err := s.db.ReorderSchedules(ctx, ids); err != nil {
			return nil, err
		}
		s.schedulesChanged()
		s.wakeSchedules()
		return terminalOK, nil
	case "schedules.clear":
		if err := s.db.ClearSchedules(ctx); err != nil {
			return nil, err
		}
		s.schedulesChanged()
		return terminalOK, nil
	}

	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	var notBefore *float64
	var text *string
	if method == "schedules.update" {
		if value := fields["notBefore"]; len(value) > 0 {
			notBefore = issues.scheduleTime(value)
		}
		if value := fields["text"]; len(value) > 0 {
			text = issues.text(value, []any{"text"}, 0, 100000, true)
		}
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	switch method {
	case "schedules.runNow":
		return s.runScheduledNow(ctx, id)
	case "schedules.update", "schedules.cancel":
		run, err := s.db.EditSchedule(ctx, id, func(run *store.ScheduledRun) error {
			if method == "schedules.cancel" {
				run.Status = "cancelled"
				return nil
			}
			run.CheckAt = nil
			if _, ok := fields["notBefore"]; ok {
				run.NotBefore = notBefore
			}
			if text != nil {
				target, err := object(run.Target)
				if err != nil || string(target["kind"]) != `"conversation"` {
					return protocol.Reject("schedule-no-text", "only a conversation run sends a message")
				}
				target["text"] = encodeJSON(*text)
				run.Target = encodeJSON(target)
			}
			return nil
		})
		if err == nil {
			if method == "schedules.cancel" {
				s.broadcastScheduledTask(ctx, run)
			}
			if run.RoutineID != nil {
				s.routinesChanged()
			}
			s.schedulesChanged()
			s.broadcastScheduledLimit(ctx, run)
			s.wakeSchedules()
		}
		return run, err
	}
	return nil, invalid("unknown schedule method")
}

func (s *Server) createScheduledRun(ctx context.Context, target scheduledTarget, notBefore *float64, originalText string) (store.ScheduledRun, error) {
	run := store.ScheduledRun{ID: uuid.NewString(), NotBefore: notBefore}
	switch target.Kind {
	case "task":
		task, err := s.db.Task(ctx, target.TaskID)
		if rejection := rejectionReason(err); rejection == "task-not-found" || rejection == "task-id-ambiguous" ||
			err == nil && task.ID != target.TaskID {
			return run, protocol.Reject("task-not-found", "task-not-found")
		}
		if err != nil {
			return run, err
		}
		if err := checkTaskSchedule(task); err != nil {
			return run, err
		}
		dependencies, err := s.taskDependencies(ctx, task.DependsOn)
		if err != nil {
			return run, err
		}
		if unfinishedScheduleDependencies(dependencies) {
			reason := "dependencies-unfinished"
			if task.ConversationID != nil {
				reason = "planning"
			}
			return run, protocol.Reject(reason, reason)
		}
		target.TaskID, run.Title, run.Agent = task.ID, task.Title, *task.Agent
	case "conversation":
		conversation, err := s.db.Conversation(ctx, target.ConversationID)
		if err != nil {
			return run, err
		}
		run.Title, run.Agent = conversation.Title, conversation.Agent
		if err := checkConversationSchedule(conversation); err != nil {
			return run, err
		}
		if len(target.Images) > 0 {
			if _, err := s.chatImagesForAgent(run.Agent, target.Images); err != nil {
				return run, err
			}
		}
		if len(target.References) > 0 {
			normalized, err := normalizeChatReferences(originalText, target.References)
			if err != nil {
				return run, err
			}
			target.References = encodeChatReferences(normalized, 0)
		}
		if *target.Text == "" && len(target.Images) == 0 {
			if conversation.SessionID != nil {
				if _, err := s.readyDaemon(ctx); err != nil {
					return run, err
				}
				conversation, err = s.db.Conversation(ctx, conversation.ID)
				if err != nil {
					return run, err
				}
			}
			target.Plan = s.waitingSchedulePlan(conversation)
		}
	default:
		return run, invalid("target must be a task or conversation")
	}
	run.Target = encodeJSON(target)
	run, err := s.db.InsertSchedule(ctx, run, target.TaskID, target.ConversationID)
	if err == nil {
		s.schedulesChanged()
		s.broadcastScheduledLimit(ctx, run)
		s.wakeSchedules()
	}
	return run, err
}

func unfinishedScheduleDependencies(dependencies []protocol.Task) bool {
	return slices.ContainsFunc(dependencies, func(task protocol.Task) bool { return task.Status != protocol.Done })
}

func checkTaskSchedule(task protocol.Task) error {
	switch {
	case task.SquadID != nil:
		return protocol.Reject("squad-schedule-unsupported", "squad-schedule-unsupported")
	case task.Status != protocol.Pending:
		return protocol.Reject("not-pending", "not-pending")
	case len(task.Repos) == 0:
		return protocol.Reject("missing-repo", "missing-repo")
	case task.Agent == nil:
		return protocol.Reject("missing-agent", "missing-agent")
	default:
		return checkScheduledAgent(*task.Agent)
	}
}

func checkConversationSchedule(conversation store.Conversation) error {
	switch {
	case conversation.HelperOf != nil:
		return protocol.Reject("chat-option-invalid", "小助手不能无人值守执行")
	case conversation.ArchivedAt != nil:
		return protocol.Reject("conversation-archived", "take the conversation out of the archive first")
	case string(conversation.Channel) != "null":
		return protocol.Reject("channel-managed", "this conversation answers a chat platform")
	case conversation.SquadRunID != nil || conversation.ParentConversationID != nil || conversation.WorkspaceReadOnly:
		return protocol.Reject("squad-managed", "this conversation cannot run unattended")
	default:
		return checkScheduledAgent(conversation.Agent)
	}
}

func checkScheduledAgent(agent string) error {
	if !supportedChatAgent(agent) || agent == "cursor" || agent == "antigravity" {
		return protocol.Reject("agent-unattended-unsupported", agent+" cannot run unattended")
	}
	return nil
}

func (s *Server) StartSchedules(freshInstall bool) error {
	s.schedules.mu.Lock()
	defer s.schedules.mu.Unlock()
	if s.schedules.done != nil {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if freshInstall {
		s.initializeScheduledRunSettings()
	}
	if err := s.updateRoutineClocks(s.ctx, time.Now()); err != nil {
		return err
	}
	if err := s.recoverScheduledClaims(s.ctx); err != nil {
		return err
	}
	s.schedules.done = make(chan struct{})
	go s.runSchedules()
	return nil
}

func (s *Server) schedulesChanged() {
	s.schedules.announceMu.Lock()
	defer s.schedules.announceMu.Unlock()
	s.wakeAwake()
	runs, err := s.db.ScheduleList(s.ctx)
	if err == nil {
		s.broadcast("schedules.changed", map[string]any{"runs": runs})
	} else if s.ctx.Err() == nil {
		log.Printf("list scheduled runs for notification: %v", err)
	}
}

func (s *Server) wakeSchedules() {
	select {
	case s.schedules.wake <- struct{}{}:
	default:
	}
}

func (s *Server) releaseScheduledConversation(ctx context.Context, id string, at int64) {
	s.clearLimitStreak(id)
	cancelled, released, err := s.db.ReleaseScheduledConversation(ctx, id, at)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("release scheduled conversation: %v", err)
		}
		return
	}
	if cancelled {
		s.schedulesChanged()
		if runs, err := s.db.ResumeSchedules(ctx, id); err == nil {
			for _, run := range runs {
				if run.Error != nil && *run.Error == "user-continued" && run.SettledAt != nil && *run.SettledAt >= at {
					s.broadcastScheduledLimit(ctx, run)
				}
			}
		}
	}
	if cancelled || released {
		s.wakeSchedules()
	}
}

func rejectionReason(err error) string {
	if rpc, ok := errors.AsType[*protocol.RPCError](err); ok && rpc.Data != nil {
		return rpc.Data.Reason
	}
	return ""
}

func (s *Server) saveScheduleState(ctx context.Context, run store.ScheduledRun, previous string) error {
	changed, err := s.db.SaveScheduleState(ctx, run, previous)
	if err == nil && changed {
		if scheduleTarget(run).AfterDependencies && run.Status != "waiting" && run.Status != "starting" {
			s.broadcastScheduledTask(ctx, run)
		}
		s.schedulesChanged()
		s.broadcastScheduledLimit(ctx, run)
		if run.RoutineID != nil {
			s.routinesChanged()
			s.wakeSchedules()
		}
	}
	return err
}

func (s *Server) broadcastScheduledTask(ctx context.Context, run store.ScheduledRun) {
	target := scheduleTarget(run)
	if target.Kind == "task" {
		if task, err := s.db.Task(ctx, target.TaskID); err == nil {
			s.taskChanged(task)
		}
	}
}
