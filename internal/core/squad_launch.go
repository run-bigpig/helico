package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type squadPlanRef struct {
	StageID   string `json:"stageId"`
	RequestID string `json:"requestId"`
}

type squadTaskLaunch struct {
	squad          squadRecord
	conversationID string
	profile        *agentProfile
	options        taskChatOptions
	pinned         map[string]string
	brief          string
	planning       bool
	resume         bool
}

func (s *Server) readSquad(ctx context.Context, id string) (squadRecord, error) {
	var squad squadRecord
	raw, err := s.db.Squad(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return squad, protocol.Reject("squad-not-found", "团队不存在")
	}
	if err == nil {
		err = json.Unmarshal(raw, &squad)
	}
	if err == nil && squad.ArchivedAt != nil {
		return squad, protocol.Reject("squad-archived", "团队已归档")
	}
	return squad, err
}

func (s *Server) startSquadTask(ctx context.Context, task protocol.Task, fields map[string]json.RawMessage, explicit bool) (protocol.Task, error) {
	input := struct {
		SquadID, PermissionMode string
		AllowBypass, PlanFirst  bool
		Plan                    *squadPlanRef
	}{SquadID: derefText(task.SquadID), PermissionMode: "ask"}
	if !explicit {
		var launch struct{ PermissionMode string }
		if json.Unmarshal(task.Launch, &launch) == nil && launch.PermissionMode != "" {
			input.PermissionMode = launch.PermissionMode
		}
	}
	if json.Unmarshal(encodeJSON(fields), &input) != nil || !channelUUID(input.SquadID) || explicit && fields["squadId"] == nil ||
		input.Plan != nil && (!channelUUID(input.Plan.StageID) || input.Plan.RequestID == "" || textLength(input.Plan.RequestID) > 200) {
		return task, invalid("invalid squad start options")
	}
	for _, key := range []string{"squadId", "permissionMode", "allowBypass", "planFirst", "plan"} {
		if string(fields[key]) == "null" {
			return task, invalid(key + " cannot be null")
		}
	}
	planning := input.PlanFirst && input.Plan == nil
	if task.Status != protocol.Pending && !(input.Plan != nil && task.Status == protocol.Running) {
		return task, protocol.Reject("not-pending", "not-pending")
	}
	if len(task.Repos) == 0 {
		return task, protocol.Reject("missing-repo", "missing-repo")
	}
	if !planning {
		dependencies, err := s.taskDependencies(ctx, task.DependsOn)
		if err != nil {
			return task, err
		}
		if unfinishedScheduleDependencies(dependencies) {
			return task, protocol.Reject("dependencies-unfinished", "dependencies-unfinished")
		}
	}
	previous, err := s.latestSquadRun(ctx, task.ID)
	if err != nil {
		return task, err
	}
	if previous != nil && (previous.State == "running" || slices.ContainsFunc(previous.Works, squadWorkActive)) {
		return task, protocol.Reject("squad-busy", "团队正在运行")
	}
	call, err := s.squadCallForTask(ctx, task.ID)
	if err != nil {
		return task, err
	}
	var squad squadRecord
	var pinned map[string]string
	if call == nil {
		squad, err = s.readSquad(ctx, input.SquadID)
		if err != nil {
			return task, err
		}
		if err := s.resolveSquadProfiles(ctx, &squad); err != nil {
			return task, err
		}
	} else {
		squad = call.Squad
		if input.SquadID != squad.ID || slices.Index(delegationModes, input.PermissionMode) < slices.Index(delegationModes, call.PermissionMode) {
			return task, protocol.Reject("squad-call-forbidden", "团队委派沿用发起时的成员和授权")
		}
		input.AllowBypass = input.AllowBypass && call.AllowBypass
		pinned, err = s.squadCallWorktreeStarts(ctx, *call, task)
		if err != nil {
			return task, err
		}
	}
	leaderIndex := slices.IndexFunc(squad.Members, func(member squadMember) bool { return member.ID == squad.LeaderID })
	if leaderIndex < 0 || squad.Members[leaderIndex].Capability != "readOnly" {
		return task, protocol.Reject("squad-leader-read-only", "队长必须是只读成员")
	}
	if err := validateSquadMode(squad, input.PermissionMode, input.AllowBypass); err != nil {
		return task, err
	}
	leader := squad.Members[leaderIndex]
	if call != nil {
		if err := s.squadMemberAllowed(leader); err != nil {
			return task, err
		}
	}
	mode := squadReadMode(leader.Agent)
	if planning {
		mode = "plan"
		if err := s.validateSquadMember(ctx, leader, mode); err != nil {
			return task, err
		}
	} else {
		for _, member := range squad.Members {
			memberMode := input.PermissionMode
			if member.Capability == "readOnly" {
				memberMode = squadReadMode(member.Agent)
			}
			if err := s.validateSquadMember(ctx, member, memberMode); err != nil {
				return task, err
			}
		}
	}
	capacity, err := s.agentCallCapacity(ctx, leader.Agent, derefText(task.ConversationID))
	if err != nil {
		return task, err
	}
	if !capacity {
		return task, protocol.Reject("agent-capacity", "智能体并发数已达上限")
	}
	var existing store.Conversation
	var plan = task.Plan
	if task.ConversationID != nil {
		existing, err = s.db.Conversation(ctx, *task.ConversationID)
		if err != nil {
			return task, err
		}
	}
	if input.Plan != nil {
		plan, err = s.transferSquadPlan(ctx, existing, *input.Plan)
		if err != nil {
			return task, err
		}
	} else if !planning && string(plan) != "null" {
		if fields, err := object(plan); err == nil {
			fields["approved"] = json.RawMessage("true")
			plan = encodeJSON(fields)
		}
	}
	if existing.ID != "" {
		policy := stopIdleChat
		if input.Plan != nil {
			policy = stopAnyChat
		}
		if err := s.stopConversationSession(ctx, existing.ID, policy); err != nil {
			return task, err
		}
	}
	options := taskChatOptions{PermissionMode: mode, Model: leader.Model, Effort: leader.Effort}
	if leader.Profile != nil {
		options.ModelProvider = leader.Profile.ModelProvider
	}
	launch := squadTaskLaunch{squad: squad, conversationID: existing.ID, options: options, profile: leader.Profile,
		pinned: pinned, planning: planning, resume: !planning && existing.PlanOnly && existing.Agent == leader.Agent && string(plan) != "null"}
	if call != nil {
		launch.brief = "此任务来自主会话的团队委派。请派开发成员完成必要验证，并把任务改动提交到各自任务分支，之后才提交成果。主会话会负责合并和验证。不要 push、合并或切换分支。"
	}
	if launch.conversationID == "" {
		launch.conversationID = uuid.NewString()
	}
	if existing.ID != "" && options.ModelProvider != nil && !sameText(options.ModelProvider, existing.ModelProvider) {
		return task, protocol.Reject("model-provider-fixed", "任务的服务商在第一次启动时已定下")
	}
	task.SquadID, task.Agent, task.Plan = &squad.ID, &leader.Agent, plan
	launchFields, err := object(task.Launch)
	if err != nil {
		return task, err
	}
	launchFields["permissionMode"] = encodeJSON(input.PermissionMode)
	task.Launch = encodeJSON(launchFields)
	var run squadRunRecord
	var runJSON json.RawMessage
	if !planning {
		now := time.Now().UnixMilli()
		run = squadRunRecord{ID: uuid.NewString(), TaskID: task.ID, Squad: squad, LeaderConversationID: task.ConversationID,
			State: "running", PermissionMode: input.PermissionMode, AllowBypass: input.AllowBypass, Works: []squadWorkRecord{}, CreatedAt: now, UpdatedAt: now}
		runJSON = encodeJSON(run)
	}
	saved, err := s.db.AssignSquadTask(ctx, task, run.ID, runJSON)
	if err != nil {
		return task, err
	}
	s.taskChanged(saved)
	if planning {
		return s.startTaskChat(ctx, saved, nil, false, &launch)
	}
	s.broadcast("squads.runChanged", map[string]any{"run": run})
	started, launchErr := s.startTaskChat(ctx, saved, nil, false, &launch)
	s.squadWrites.Lock()
	defer s.squadWrites.Unlock()
	current, err := s.readSquadRun(ctx, run.ID)
	if err != nil {
		return started, errors.Join(launchErr, err)
	}
	current.LeaderConversationID = started.ConversationID
	if launchErr != nil {
		current.State = "paused"
		if task, err := s.db.Task(ctx, saved.ID); err == nil {
			current.LeaderConversationID = task.ConversationID
		}
	}
	return started, errors.Join(launchErr, s.saveSquadRun(ctx, current))
}

func (s *Server) resolveSquadProfiles(ctx context.Context, squad *squadRecord) error {
	for index := range squad.Members {
		member := &squad.Members[index]
		if member.ProfileID == nil {
			// Only the profile selected in the catalog may contribute credentials or tools.
			member.Profile = nil
			continue
		}
		profile, err := s.readAgentProfile(ctx, *member.ProfileID)
		if err != nil {
			return err
		}
		switch {
		case profile.ArchivedAt != nil:
			return protocol.Reject("profile-archived", "智能体已归档")
		case profile.Audience == "channels":
			return protocol.Reject("profile-for-channels", "渠道专用智能体不能用于团队")
		case member.Capability == "develop" && profile.Capability != "develop":
			return protocol.Reject("agent-call-forbidden", "只读智能体不能作为开发成员")
		}
		member.Profile = &profile
		member.Agent, member.Model, member.Effort = profile.Agent, profile.Model, profile.Effort
	}
	return nil
}

func squadReadMode(agent string) string {
	return chatPermissionModes(agent, false, true, false)[0]
}

func validateSquadMode(squad squadRecord, mode string, allowBypass bool) error {
	if !slices.Contains(delegationModes, mode) || mode == "bypass" && !allowBypass {
		return protocol.Reject("chat-option-invalid", "团队开发成员不共同支持此权限模式")
	}
	for _, member := range squad.Members {
		if member.Capability == "develop" && (!supportsChatMode(member.Agent, mode) || member.Agent == "zcode" && mode == "auto") {
			return protocol.Reject("chat-option-invalid", "团队开发成员不共同支持此权限模式")
		}
	}
	return nil
}

func (s *Server) validateSquadMember(ctx context.Context, member squadMember, mode string) error {
	if !supportedChatAgent(member.Agent) || member.Capability == "readOnly" && member.Agent == "antigravity" {
		return protocol.Reject("agent-unavailable", member.Name+" 无法按团队权限运行")
	}
	if !supportsChatMode(member.Agent, mode) {
		return protocol.Reject("chat-option-invalid", member.Agent+" does not support "+mode)
	}
	request := map[string]string{"agent": member.Agent}
	if member.Profile != nil && member.Profile.ModelProvider != nil {
		provider, _, err := s.modelProviderForStage(ctx, member.Profile.ModelProvider, "", member.Agent, true)
		if err != nil {
			return err
		}
		return provider.validateOptions(member.Agent, member.Model, member.Effort)
	}
	if member.Model == nil && member.Effort == nil {
		return nil
	}
	catalog, err := s.chatCatalogCall(ctx, encodeJSON(request))
	if err != nil {
		return err
	}
	if catalog != nil {
		for _, candidate := range catalog.Models {
			if member.Model != nil && candidate.ID != *member.Model || member.Model == nil && !candidate.IsDefault {
				continue
			}
			if member.Effort == nil || slices.Contains(candidate.Efforts, *member.Effort) {
				return nil
			}
			break
		}
	}
	return protocol.Reject("chat-option-invalid", "智能体目录不支持团队成员的模型或推理档位："+member.Name)
}

func (s *Server) transferSquadPlan(ctx context.Context, conversation store.Conversation, ref squadPlanRef) (json.RawMessage, error) {
	if conversation.ID == "" {
		return nil, protocol.Reject("no-chat", "no-chat")
	}
	if conversation.SessionID != nil {
		if _, err := s.readyDaemon(ctx); err != nil {
			return nil, err
		}
	}
	stages, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return nil, err
	}
	gone := protocol.Reject("chat-request-gone", "规划已执行或不存在")
	if len(stages) == 0 || stages[len(stages)-1].ID != ref.StageID ||
		!conversation.PlanOnly && derefText(conversation.ChatOptions.PermissionMode) != "plan" {
		return nil, gone
	}
	items, err := s.stageChatItems(ctx, stages[len(stages)-1])
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item["kind"] != "approval" || item["requestId"] != ref.RequestID || item["resolution"] != nil ||
			(item["tool"] != "plan" && item["tool"] != "ExitPlanMode" && item["tool"] != cursorPlanMethod) {
			continue
		}
		if markdown, _ := item["detail"].(string); strings.TrimSpace(markdown) != "" {
			return encodeJSON(map[string]any{"markdown": markdown, "agent": conversation.Agent, "approved": true,
				"requestId": ref.RequestID, "stageId": ref.StageID, "createdAt": time.Now().UnixMilli()}), nil
		}
	}
	return nil, gone
}
