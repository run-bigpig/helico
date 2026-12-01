package core

import (
	"context"
	"encoding/json"
	"time"

	"helico/internal/protocol"
	"helico/internal/store"
)

type agentCallResumeCheck struct {
	Blocker    *string `json:"blocker"`
	TurnsSince int     `json:"turnsSince"`
	RedoneBy   *string `json:"redoneBy"`
}

func (s *Server) chechelicoCallResume(ctx context.Context, raw json.RawMessage) (agentCallResumeCheck, error) {
	var input struct{ ID, CallID string }
	var check agentCallResumeCheck
	if json.Unmarshal(raw, &input) != nil || !channelUUID(input.ID) || !channelUUID(input.CallID) {
		return check, invalid("expected conversation and call IDs")
	}
	call, err := s.ownedAgentCall(ctx, input.ID, input.CallID)
	if err != nil {
		return check, err
	}
	return s.agentCallResumeStatus(ctx, call)
}

func (s *Server) agentCallResumeStatus(ctx context.Context, call agentCallRecord) (agentCallResumeCheck, error) {
	var check agentCallResumeCheck
	parent, err := s.lookupDelegationChat(ctx, call.ParentID)
	if err != nil {
		return check, err
	}
	since := call.UpdatedAt
	if call.EndedAt != nil {
		since = *call.EndedAt
	}
	if parent.ID != "" {
		check.TurnsSince, err = s.db.UserTurnsSinceAgentCall(ctx, parent.ID, since)
		if err != nil {
			return check, err
		}
	}
	entries, _, err := s.db.AgentCalls(ctx, call.ParentID, false)
	if err != nil {
		return check, err
	}
	for _, raw := range entries {
		var other agentCallRecord
		if err := json.Unmarshal(raw, &other); err != nil {
			return check, err
		}
		if other.ID != call.ID && other.CreatedAt > since && other.State == "completed" && other.Profile.ID == call.Profile.ID &&
			other.Profile.Agent == call.Profile.Agent && other.Instruction == call.Instruction {
			check.RedoneBy = &other.ID
			break
		}
	}
	check.Blocker, err = s.agentCallResumeBlocker(ctx, call, parent)
	return check, err
}

func (s *Server) agentCallResumeBlocker(ctx context.Context, call agentCallRecord, parent store.Conversation) (*string, error) {
	switch call.State {
	case "queued", "starting", "running", "awaiting":
		return new("open"), nil
	case "completed":
		return new("completed"), nil
	}
	switch {
	case derefText(call.Error) == agentCallNotStarted:
		return new("not-started"), nil
	case call.Attempt >= 3:
		return new("limit"), nil
	case parent.ID == "" || parent.ArchivedAt != nil:
		return new("parent-gone"), nil
	case !call.ReadOnly && agentCallCallerReadOnly(parent):
		return new("read-only"), nil
	}
	if parent.TaskID != nil {
		allowed, err := s.canDelegate(ctx, parent)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return new("parent-gone"), nil
		}
	}
	if _, err := s.db.Conversation(ctx, call.ConversationID); err != nil {
		if rejectionReason(err) == "conversation-not-found" {
			return new("gone"), nil
		}
		return nil, err
	}
	if s.agentDelegationQuota(call.Profile.Agent, call.Profile.Model, call.Profile.ModelProvider, time.Now().UnixMilli()).State == "exhausted" {
		return new("quota"), nil
	}
	return nil, nil
}

func (s *Server) resumeAgentCall(ctx context.Context, call agentCallRecord, note *string) (agentCallRecord, error) {
	if call.Workspace == "worktree" {
		return call, protocol.Reject("agent-call-resume-worktree", "worktree 委派不支持续跑，请重新委派")
	}
	check, err := s.agentCallResumeStatus(ctx, call)
	if err != nil {
		return call, err
	}
	if check.Blocker != nil {
		message := map[string]string{
			"open": "这项委派还在进行，不需要继续", "completed": "这项委派已经完成；要追问请重新委派",
			"not-started": "这项委派没有启动成功，请重新委派", "limit": "这项委派已经续跑多次，请重新委派",
			"read-only": "主会话现在只读，不能继续会修改文件的委派", "parent-gone": "主会话已关闭或不可用",
			"quota": "这个智能体的额度已用完，请等额度恢复后再继续", "gone": "这项委派的子会话已不在，请重新委派",
		}
		return call, protocol.Reject("agent-call-resume-"+*check.Blocker, message[*check.Blocker])
	}
	state := "failed"
	if call.State == "cancelled" {
		state = "cancelled"
	}
	call.ResumedFrom = &agentCallResumption{State: state, Error: call.Error, EndedAt: call.EndedAt, TurnsSince: check.TurnsSince,
		Note: optionalText(derefText(note))}
	call.Attempt++
	call.State, call.Result, call.Error, call.Waiting, call.EndedAt, call.Delivered = "queued", nil, nil, nil, nil, false
	return s.saveAgentCall(ctx, call)
}
