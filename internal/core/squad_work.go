package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (w squadWorkRecord) open() bool { return w.State == "queued" || squadWorkActive(w) }

func (w squadWorkRecord) ref() string { return "squad:" + w.ID }

func squadMemberByID(squad squadRecord, id string) (squadMember, bool) {
	for _, member := range squad.Members {
		if member.ID == id {
			return member, true
		}
	}
	return squadMember{}, false
}

func (s *Server) squadLeaderRun(ctx context.Context, conversationID string) (*squadRunRecord, error) {
	chat, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	reject := protocol.Reject("squad-not-leader", "只有正在运行的团队队长可以执行此操作")
	if chat.TaskID == nil || !chat.WorkspaceReadOnly || chat.ArchivedAt != nil {
		return nil, reject
	}
	task, err := s.db.Task(ctx, *chat.TaskID)
	if err != nil {
		return nil, err
	}
	run, err := s.latestSquadRun(ctx, *chat.TaskID)
	if err != nil {
		return nil, err
	}
	if task.Status != protocol.Running || run == nil || run.State != "running" || derefText(task.ConversationID) != conversationID {
		return nil, reject
	}
	if run.LeaderConversationID == nil {
		run.LeaderConversationID = &conversationID
	} else if *run.LeaderConversationID != conversationID {
		return nil, reject
	}
	return run, nil
}

func (s *Server) squadWorkCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		ID, MemberID, WorkID, Instruction, Capability, Summary string
		RetryOf                                                *string
	}
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || !channelUUID(input.ID) {
		return nil, invalid("expected a squad run or conversation ID")
	}
	s.squadWrites.Lock()
	defer s.squadWrites.Unlock()
	if method == "squads.retry" {
		if !channelUUID(input.WorkID) {
			return nil, invalid("expected a squad work ID")
		}
		run, err := s.readSquadRun(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		if run.State != "paused" && run.State != "running" {
			return nil, protocol.Reject("not-running", "not-running")
		}
		work, err := squadRetireRetry(&run, input.WorkID)
		if err != nil {
			return nil, err
		}
		run.Works = append(run.Works, newSquadWork(work.MemberID, work.Instruction, work.Capability, &work.ID))
		return run, s.saveSquadRun(ctx, run)
	}
	run, err := s.squadLeaderRun(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if method == "squads.finish" {
		summary := strings.TrimSpace(input.Summary)
		if summary == "" || textLength(summary) > 20000 {
			return nil, invalid("summary must contain 1–20000 characters")
		}
		if slices.ContainsFunc(run.Works, func(work squadWorkRecord) bool { return work.open() || work.State == "failed" }) {
			return nil, protocol.Reject("squad-work-unfinished", "请先完成工作并处理失败")
		}
		call, err := s.squadCallForTask(ctx, run.TaskID)
		if err != nil {
			return nil, err
		}
		if call != nil {
			task, err := s.db.Task(ctx, run.TaskID)
			if err != nil {
				return nil, err
			}
			outcomes, err := s.squadCallOutcomes(ctx, *call, task)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(outcomes, func(entry squadCallOutcome) bool {
				outcome := entry.Outcome
				return outcome.Error != nil || outcome.Changes == nil || *outcome.Changes != 0 || derefText(outcome.Branch) != entry.Branch
			}) {
				return nil, protocol.Reject("squad-work-uncommitted", "工作区尚未提交、分支已改变或 Git 状态无法确认，请派开发成员处理后再提交成果")
			}
		}
		run.Summary = &summary
		return terminalOK, s.saveSquadRun(ctx, *run)
	}
	instruction := strings.TrimSpace(input.Instruction)
	if !channelUUID(input.MemberID) || instruction == "" || textLength(instruction) > 20000 ||
		(input.Capability != "readOnly" && input.Capability != "develop") || string(fields["retryOf"]) == "null" ||
		input.RetryOf != nil && !channelUUID(*input.RetryOf) {
		return nil, invalid("invalid squad work")
	}
	if run.Summary != nil {
		return nil, protocol.Reject("squad-finishing", "团队正在提交验收")
	}
	member, found := squadMemberByID(run.Squad, input.MemberID)
	if !found || member.ID == run.Squad.LeaderID || input.Capability == "develop" && member.Capability != "develop" {
		return nil, protocol.Reject("squad-member-invalid", "该成员不能执行这项工作")
	}
	if err := s.squadMemberAllowed(member); err != nil {
		return nil, err
	}
	if input.RetryOf != nil {
		if _, err := squadRetireRetry(run, *input.RetryOf); err != nil {
			return nil, err
		}
	}
	work := newSquadWork(member.ID, instruction, input.Capability, input.RetryOf)
	run.Works = append(run.Works, work)
	return work, s.saveSquadRun(ctx, *run)
}

func newSquadWork(memberID, instruction, capability string, retryOf *string) squadWorkRecord {
	now := time.Now().UnixMilli()
	return squadWorkRecord{ID: uuid.NewString(), MemberID: memberID, Instruction: instruction, Capability: capability,
		RetryOf: retryOf, State: "queued", CreatedAt: now, UpdatedAt: now}
}

func squadRetireRetry(run *squadRunRecord, id string) (squadWorkRecord, error) {
	index := slices.IndexFunc(run.Works, func(work squadWorkRecord) bool { return work.ID == id })
	if index < 0 || (run.Works[index].State != "failed" && run.Works[index].State != "cancelled") ||
		slices.ContainsFunc(run.Works, func(work squadWorkRecord) bool { return derefText(work.RetryOf) == id }) {
		return squadWorkRecord{}, protocol.Reject("squad-work-not-retryable", "这项工作无法重试")
	}
	work := run.Works[index]
	run.Works[index].State, run.Works[index].Delivered, run.Works[index].UpdatedAt = "cancelled", true, time.Now().UnixMilli()
	return work, nil
}

func (s *Server) updateSquadRun(ctx context.Context, id string, edit func(*squadRunRecord) bool) (squadRunRecord, error) {
	s.squadWrites.Lock()
	defer s.squadWrites.Unlock()
	run, err := s.readSquadRun(ctx, id)
	if err == nil && edit(&run) {
		err = s.saveSquadRun(ctx, run)
	}
	return run, err
}

func (s *Server) updateSquadWork(ctx context.Context, runID, workID string, state string, conversationID, result, failure *string) error {
	_, err := s.updateSquadRun(ctx, runID, func(run *squadRunRecord) bool {
		for index := range run.Works {
			work := &run.Works[index]
			if work.ID == workID && work.open() && work.State != state {
				if conversationID != nil {
					work.ConversationID = conversationID
				}
				work.State, work.Result, work.Error, work.UpdatedAt = state, result, failure, time.Now().UnixMilli()
				return true
			}
		}
		return false
	})
	return err
}

func (s *Server) guardSquadMember(ctx context.Context, conversation store.Conversation, method string) error {
	if conversation.SquadRunID == nil {
		return nil
	}
	managed := protocol.Reject("squad-managed", "请通过团队任务管理成员会话")
	switch method {
	case "conversations.send", "conversations.retryTurn", "conversations.setOption", "conversations.sendQueued", "conversations.cancelQueued", "conversations.delete", "conversations.handoff":
		return managed
	case "conversations.respond":
		run, err := s.readSquadRun(ctx, *conversation.SquadRunID)
		if err != nil {
			return err
		}
		if run.State != "running" || !slices.ContainsFunc(run.Works, func(work squadWorkRecord) bool {
			return derefText(work.ConversationID) == conversation.ID && squadWorkActive(work)
		}) {
			return managed
		}
	}
	return nil
}
