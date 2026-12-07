package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/schedule"
	"helico/internal/store"
)

type routineTarget struct {
	Kind          string   `json:"kind"`
	Agent         string   `json:"agent"`
	ProjectPaths  []string `json:"projectPaths"`
	Text          string   `json:"text"`
	Images        []string `json:"images,omitzero"`
	Model         *string  `json:"model,omitempty"`
	ModelProvider *string  `json:"modelProvider,omitempty"`
	Effort        *string  `json:"effort,omitempty"`
}

func (s *Server) routineCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "routines.list":
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.db.Routines(ctx)
	case "routines.runs":
		var issues taskParamIssues
		fields := issues.params(raw)
		if err := issues.err(); err != nil {
			return nil, err
		}
		id := issues.format(fields["routineId"], []any{"routineId"}, taskParamUUID, "uuid")
		before := float64(1<<53 - 1)
		if value, ok := fields["before"]; ok && string(value) != "null" {
			before, _ = issues.number(value, []any{"before"})
		}
		limit := 50
		if value, ok := fields["limit"]; ok {
			limit = int(issues.integer(value, []any{"limit"}, 1, 50))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.db.RoutineRuns(ctx, id, before, limit)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	create := method == "routines.create"
	id := uuid.NewString()
	if !create {
		field := "id"
		switch method {
		case "routines.markAllSeen":
			field = "routineId"
		case "routines.markSeen":
			field = "runId"
		}
		id = issues.format(fields[field], []any{field}, taskParamUUID, "uuid")
	}
	var patch routinePatch
	if create || method == "routines.update" {
		patch = parseRoutinePatch(fields, create, &issues)
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	switch method {
	case "routines.create", "routines.update":
		routine, err := s.db.WriteRoutine(ctx, id, create, func(routine *store.Routine) error {
			return s.editRoutine(routine, patch)
		})
		if err != nil {
			return nil, err
		}
		s.routinesChanged()
		s.schedulesChanged()
		s.wakeSchedules()
		return routine, nil
	case "routines.delete":
		detached, err := s.db.DeleteRoutine(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, conversationID := range detached {
			s.broadcastConversation(ctx, conversationID)
		}
		s.routinesChanged()
		s.schedulesChanged()
		s.wakeSchedules()
		return terminalOK, nil
	case "routines.markSeen", "routines.markAllSeen":
		changed, err := s.db.MarkRoutineSeen(ctx, id, method == "routines.markAllSeen")
		if changed {
			s.routinesChanged()
		}
		return terminalOK, err
	case "routines.runNow":
		if err := s.beginManualSchedule(); err != nil {
			return nil, err
		}
		defer s.schedules.manual.Done()
		routine, err := s.db.Routine(ctx, id)
		if err != nil {
			return nil, err
		}
		run, inserted, err := s.db.EnqueueRoutine(ctx, newRoutineRun(routine, time.Now().UnixMilli()), nil, nil, true)
		if err != nil {
			return nil, err
		}
		if !inserted {
			return nil, protocol.Reject("schedule-busy", "a run for this moment already exists")
		}
		s.schedulesChanged()
		s.routinesChanged()
		run, err = s.attemptScheduledRun(s.ctx, run)
		s.wakeSchedules()
		return run, err
	default:
		return nil, invalid("unknown routine method")
	}
}

func (s *Server) editRoutine(routine *store.Routine, patch routinePatch) error {
	if patch.Title != nil {
		routine.Title = *patch.Title
	}
	if routine.Title == "" {
		return protocol.Reject("invalid-params", "a routine needs a title")
	}
	if patch.Enabled != nil {
		routine.Enabled = *patch.Enabled
	}
	var recurrence schedule.Recurrence
	if patch.Schedule != nil {
		recurrence = *patch.Schedule
	} else if err := json.Unmarshal(routine.Schedule, &recurrence); err != nil {
		return protocol.Reject("routine-invalid-schedule", "the schedule names no time")
	}
	if !recurrence.Valid() {
		return protocol.Reject("routine-invalid-schedule", "the schedule names no time")
	}
	routine.Schedule = encodeJSON(recurrence)
	if patch.Schedule != nil || patch.Enabled != nil {
		routine.NextRunAt = nil
		if routine.Enabled {
			routine.NextRunAt = recurrence.Next(time.Now())
		}
	}
	var target routineTarget
	if patch.Target != nil {
		target = *patch.Target
	} else {
		if err := json.Unmarshal(routine.Target, &target); err != nil || target.Kind != "new" ||
			target.ProjectPaths == nil || len(target.ProjectPaths) > protocol.MaxTaskRepos || len(target.Images) > 10 {
			return invalid("invalid routine target")
		}
		for i, path := range target.ProjectPaths {
			target.ProjectPaths[i] = strings.Trim(path, taskTextWhitespace)
			if target.ProjectPaths[i] == "" {
				return invalid("project paths cannot be empty")
			}
		}
		target.Text = strings.Trim(target.Text, taskTextWhitespace)
	}
	if target.Agent == "auto" {
		target.Model, target.Effort, target.ModelProvider = nil, nil, nil
	} else if err := checkScheduledAgent(target.Agent); err != nil {
		return err
	}
	if target.Text == "" && len(target.Images) == 0 {
		return protocol.Reject("routine-no-prompt", "a routine needs an instruction or images")
	}
	if _, err := s.chatImagesForAgent(target.Agent, target.Images); err != nil {
		return err
	}
	routine.Target = encodeJSON(target)
	return nil
}

func routineAgent(routine store.Routine) string {
	var target routineTarget
	_ = json.Unmarshal(routine.Target, &target)
	if target.Agent == "auto" {
		// The default when no quota ranking is available.
		return "claude"
	}
	return target.Agent
}

func newRoutineRun(routine store.Routine, dueAt int64) store.ScheduledRun {
	return store.ScheduledRun{ID: uuid.NewString(), Title: routine.Title, Agent: routineAgent(routine),
		Target: encodeJSON(map[string]string{"kind": "routine", "routineId": routine.ID}), RoutineID: &routine.ID, DueAt: &dueAt}
}

func (s *Server) routinesChanged() {
	s.schedules.routineAnnounceMu.Lock()
	defer s.schedules.routineAnnounceMu.Unlock()
	routines, err := s.db.Routines(s.ctx)
	if err == nil {
		s.broadcast("routines.changed", map[string]any{"routines": routines})
	} else if s.ctx.Err() == nil {
		log.Printf("list routines for notification: %v", err)
	}
}

func (s *Server) updateRoutineClocks(ctx context.Context, now time.Time) error {
	routines, err := s.db.Routines(ctx)
	if err != nil {
		return err
	}
	for _, routine := range routines {
		if !routine.Enabled || routine.NextRunAt != nil && *routine.NextRunAt <= now.UnixMilli() {
			continue
		}
		var recurrence schedule.Recurrence
		if json.Unmarshal(routine.Schedule, &recurrence) != nil || !recurrence.Valid() {
			continue
		}
		next := recurrence.Next(now)
		if next == nil && routine.NextRunAt == nil || next != nil && routine.NextRunAt != nil && *next == *routine.NextRunAt {
			continue
		}
		if err := s.db.SetRoutineClock(ctx, routine.ID, routine.NextRunAt, next, true); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) advanceRoutines(ctx context.Context, now time.Time) error {
	routines, err := s.db.DueRoutines(ctx, now.UnixMilli())
	if err != nil {
		return err
	}
	for _, routine := range routines {
		var recurrence schedule.Recurrence
		if json.Unmarshal(routine.Schedule, &recurrence) != nil || !recurrence.Valid() {
			if err := s.db.SetRoutineClock(ctx, routine.ID, routine.NextRunAt, nil, false); err != nil {
				return err
			}
			s.routinesChanged()
			continue
		}
		due := recurrence.Latest(now)
		if due == nil {
			due = routine.NextRunAt
		}
		_, inserted, err := s.db.EnqueueRoutine(ctx, newRoutineRun(routine, *due), routine.NextRunAt, recurrence.Next(now), false)
		if err != nil {
			return err
		}
		if inserted {
			s.schedulesChanged()
			s.routinesChanged()
		}
	}
	return nil
}

func (s *Server) reconcileRoutineRuns(ctx context.Context, now int64) error {
	runs, err := s.db.UnfinishedRoutineRuns(ctx)
	if err != nil {
		return err
	}
	changed := false
	for _, run := range runs {
		outcome, at, problem, err := s.routineRunOutcome(ctx, run, now)
		if err != nil {
			return err
		}
		if outcome == "" {
			continue
		}
		set, err := s.db.SetRoutineOutcome(ctx, run.ID, outcome, at, problem)
		if err != nil {
			return err
		}
		changed = changed || set
	}
	if changed {
		s.routinesChanged()
	}
	return nil
}

func (s *Server) routineRunOutcome(ctx context.Context, run store.ScheduledRun, now int64) (string, int64, *string, error) {
	conversation, err := s.db.Conversation(ctx, run.ID)
	if rejectionReason(err) == "conversation-not-found" {
		return "interrupted", now, new("conversation-not-found"), nil
	}
	if err != nil {
		return "", 0, nil, err
	}
	if conversation.SessionID != nil {
		if _, err := s.readyDaemon(ctx); err != nil {
			return "", 0, nil, err
		}
		conversation, err = s.db.Conversation(ctx, run.ID)
		if err != nil {
			return "", 0, nil, err
		}
	}
	stages, err := s.db.Stages(ctx, run.ID)
	if err != nil {
		return "", 0, nil, err
	}
	var limitWaiting bool
	for i := len(stages) - 1; i >= 0; i-- {
		stage := stages[i]
		driver := newChatDriver(stage.Agent, stage.ID)
		if _, err := readChatLog(s.chatLog(run.ID, stage.ID), driver); err != nil {
			return "", 0, nil, err
		}
		for _, item := range slices.Backward(driver.page()) {
			id, _ := item["id"].(string)
			if item["kind"] != "turn" || !strings.HasPrefix(id, "turn:schedule:") {
				continue
			}
			if limit := driver.items["limit:"+strings.TrimPrefix(id, "turn:")]; limit["kind"] == "usageLimit" {
				resume, err := s.db.ScheduleForLimit(ctx, run.ID, usageLimitRef(limit))
				if err != nil {
					return "", 0, nil, err
				}
				if resume != nil && (resume.Status == "waiting" || resume.Status == "starting" || resume.Status == "started") {
					limitWaiting = true
					continue
				}
			}
			outcome, _ := item["state"].(string)
			if !slices.Contains([]string{"completed", "failed", "interrupted"}, outcome) {
				continue
			}
			at, _ := item["at"].(int64)
			if at == 0 {
				at = now
			}
			var problem *string
			if text, _ := item["error"].(string); text != "" {
				problem = &text
			}
			return outcome, at, problem, nil
		}
	}
	if view := s.conversationView(conversation); view.Chat != nil {
		if view.Chat.Turn == "awaiting" {
			return "awaiting", now, nil, nil
		}
		return "", 0, nil, nil
	}
	if limitWaiting {
		// A resume can relaunch a stopped stage after the reset.
		return "", 0, nil, nil
	}
	return "interrupted", now, new("agent-lost"), nil
}

func (s *Server) fireRoutine(ctx context.Context, run store.ScheduledRun, id, mode string) (*string, error) {
	routine, err := s.db.Routine(ctx, id)
	if err != nil {
		return nil, err
	}
	if !routine.Enabled {
		return nil, protocol.Reject("routine-paused", "this routine is paused")
	}
	var target routineTarget
	if json.Unmarshal(routine.Target, &target) != nil || target.Kind != "new" {
		return nil, protocol.Reject("routine-invalid-target", "this routine has an invalid target")
	}
	conversation, err := s.db.Conversation(ctx, run.ID)
	if rejectionReason(err) == "conversation-not-found" {
		model := s.resolveDefaultModel(run.Agent, taskChatOptions{Model: target.Model, ModelProvider: target.ModelProvider, Effort: target.Effort})
		permission, err := s.scheduledPermission(ctx, run.Agent, mode, model.Model, model.ModelProvider, nil)
		if err != nil {
			return nil, err
		}
		fields := map[string]any{"agent": run.Agent, "projectPaths": target.ProjectPaths, "deferStart": true,
			"permissionMode": permission, "allowBypass": mode == "bypass"}
		if target.Model != nil {
			fields["model"] = *target.Model
		}
		if target.ModelProvider != nil {
			fields["modelProvider"] = *target.ModelProvider
		}
		if target.Effort != nil {
			fields["effort"] = *target.Effort
		}
		now := time.Now()
		title := fmt.Sprintf("%s · %d月%d日 %02d:%02d", routine.Title, now.Month(), now.Day(), now.Hour(), now.Minute())
		origin := conversationOrigin{ID: run.ID, Title: title, RoutineID: &routine.ID}
		conversation, err = s.createConversation(ctx, encodeJSON(fields), origin)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if received, _, err := s.scheduledDelivery(ctx, run); received || err != nil {
		return &conversation.ID, err
	}
	message := scheduledTarget{Kind: "conversation", ConversationID: conversation.ID, Text: &target.Text, Images: target.Images}
	err = s.fireScheduledConversation(ctx, conversation, message, mode, "schedule:"+run.ID)
	return &conversation.ID, err
}
