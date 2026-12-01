package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type agentCallRecord struct {
	ID             string               `json:"id"`
	ParentID       string               `json:"parentId"`
	ConversationID string               `json:"conversationId"`
	Profile        agentProfile         `json:"profile"`
	Instruction    string               `json:"instruction"`
	Ref            *string              `json:"ref"`
	PermissionMode string               `json:"permissionMode"`
	ReadOnly       bool                 `json:"readOnly"`
	Workspace      string               `json:"workspace"`
	Worktree       *agentCallWorktree   `json:"worktree"`
	State          string               `json:"state"`
	Waiting        *string              `json:"waiting"`
	Result         *string              `json:"result"`
	Error          *string              `json:"error"`
	Delivered      bool                 `json:"delivered"`
	Attempt        int                  `json:"attempt"`
	EndedAt        *int64               `json:"endedAt"`
	ResumedFrom    *agentCallResumption `json:"resumedFrom"`
	CreatedAt      int64                `json:"createdAt"`
	UpdatedAt      int64                `json:"updatedAt"`
}

type agentCallResumption struct {
	State      string  `json:"state"`
	Error      *string `json:"error"`
	EndedAt    *int64  `json:"endedAt"`
	TurnsSince int     `json:"turnsSince"`
	Note       *string `json:"note"`
}

type agentDelegation struct {
	mu      sync.Mutex
	started bool
	wake    chan struct{}
	done    chan struct{}
	setups  map[string]context.CancelFunc
	setting sync.WaitGroup
}

func (controller *agentDelegation) wait() {
	controller.mu.Lock()
	delegationStarted := controller.started
	controller.mu.Unlock()
	if delegationStarted {
		<-controller.done
		controller.setting.Wait()
	}
}

const agentCallNotStarted = "成员启动中断，请重新委派"

var delegationModes = []string{"bypass", "auto", "acceptEdits", "ask"}

func (c agentCallRecord) open() bool {
	return c.State == "queued" || c.State == "starting" || c.State == "running" || c.State == "awaiting"
}

func (c agentCallRecord) turnRef() string {
	ref := "agent-call:" + c.ID
	return agentAttemptRef(ref, c.Attempt)
}

func agentAttemptRef(id string, attempt int) string {
	if attempt == 0 {
		return id
	}
	return fmt.Sprintf("%s#%d", id, attempt)
}

func decodeAgentCall(data json.RawMessage) (agentCallRecord, error) {
	call := agentCallRecord{Workspace: "shared"}
	err := json.Unmarshal(data, &call)
	return call, err
}

func (s *Server) ownedAgentCall(ctx context.Context, parent, id string) (agentCallRecord, error) {
	data, err := s.db.AgentCall(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return agentCallRecord{}, protocol.Reject("agent-call-not-found", "委派记录不存在")
	}
	if err != nil {
		return agentCallRecord{}, err
	}
	call, err := decodeAgentCall(data)
	if err == nil && call.ParentID != parent {
		err = protocol.Reject("agent-call-forbidden", "此会话不能管理这条委派")
	}
	return call, err
}

func (s *Server) saveAgentCall(ctx context.Context, call agentCallRecord) (agentCallRecord, error) {
	call.UpdatedAt = time.Now().UnixMilli()
	if call.State != "queued" {
		call.Waiting = nil
	}
	if err := s.db.SaveAgentCall(ctx, call.ID, call.ParentID, encodeJSON(call)); err != nil {
		return call, err
	}
	s.broadcast("agentCalls.changed", map[string]any{"call": call})
	s.broadcastConversation(ctx, call.ParentID)
	return call, nil
}

type agentCallInput struct {
	ID, CallID, Instruction string
	Agent, ProfileID        *string
	Model, Effort           *string
	Capability, Workspace   *string
	Ref, Note               *string
}

func (s *Server) changeAgentCall(ctx context.Context, method string, raw json.RawMessage) (agentCallRecord, error) {
	var input agentCallInput
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || !channelUUID(input.ID) {
		return agentCallRecord{}, invalid("expected a conversation ID")
	}
	for _, field := range []string{"profileId", "agent", "model", "effort", "capability", "workspace", "ref", "note"} {
		if string(fields[field]) == "null" {
			return agentCallRecord{}, invalid(field + " cannot be null")
		}
	}
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	if method == "agentCalls.dispatch" {
		call, err := s.dispatchAgentCall(ctx, input)
		if err == nil {
			s.wakeAgentDelegation()
		}
		return call, err
	}
	if !channelUUID(input.CallID) {
		return agentCallRecord{}, invalid("expected a call ID")
	}
	call, err := s.ownedAgentCall(ctx, input.ID, input.CallID)
	if err != nil {
		return call, err
	}
	switch method {
	case "agentCalls.cancel":
		if !call.open() {
			return call, nil
		}
		if err := s.stopAgentCall(ctx, call); err != nil {
			return call, err
		}
		call, err = s.endAgentCall(ctx, call, "cancelled", nil, new("用户取消了委派"))
	case "agentCalls.resume":
		if input.Note != nil {
			*input.Note = strings.TrimSpace(*input.Note)
			if textLength(*input.Note) > 4000 {
				return call, invalid("the delegation note is too long")
			}
		}
		call, err = s.resumeAgentCall(ctx, call, input.Note)
	}
	if err == nil {
		s.wakeAgentDelegation()
	}
	return call, err
}

func (s *Server) dispatchAgentCall(ctx context.Context, input agentCallInput) (agentCallRecord, error) {
	var call agentCallRecord
	instruction := strings.TrimSpace(input.Instruction)
	if instruction == "" || textLength(instruction) > 20000 ||
		(input.ProfileID == nil) == (input.Agent == nil) ||
		input.ProfileID != nil && !channelUUID(*input.ProfileID) ||
		input.Agent != nil && !slices.Contains(agentKinds, *input.Agent) {
		return call, invalid("expected an instruction and exactly one profileId or agent")
	}
	for _, field := range []*string{input.Model, input.Effort} {
		if field != nil {
			*field = strings.TrimSpace(*field)
			if *field == "" || textLength(*field) > 200 {
				return call, invalid("invalid model or effort")
			}
		}
	}
	if input.Ref != nil && (*input.Ref == "" || textLength(*input.Ref) > 200) {
		return call, invalid("invalid delegation reference")
	}
	workspace := "shared"
	if input.Workspace != nil {
		workspace = *input.Workspace
	}
	if workspace != "shared" && workspace != "worktree" {
		return call, invalid("invalid delegation workspace")
	}
	if input.Capability != nil && *input.Capability != "readOnly" && *input.Capability != "develop" {
		return call, invalid("invalid delegation capability")
	}
	parent, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return call, err
	}
	allowed, err := s.canDelegate(ctx, parent)
	if err != nil {
		return call, err
	}
	if !allowed {
		return call, protocol.Reject("agent-call-unavailable", "当前会话不能委派子任务")
	}
	entries, _, err := s.db.AgentCalls(ctx, parent.ID, false)
	if err != nil {
		return call, err
	}
	active := 0
	for _, entry := range entries {
		current, err := decodeAgentCall(entry)
		if err != nil {
			return call, err
		}
		if current.open() {
			active++
		}
		if input.Ref != nil && derefText(current.Ref) == *input.Ref {
			same := input.ProfileID != nil && current.Profile.ID == *input.ProfileID
			if input.Agent != nil && current.Profile.Agent == *input.Agent {
				_, err := s.db.AgentProfile(ctx, current.Profile.ID)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return call, err
				}
				same = errors.Is(err, sql.ErrNoRows)
			}
			if same && current.Instruction == instruction && current.Workspace == workspace {
				return current, nil
			}
			return call, invalid("委派引用已经用于其他工作")
		}
	}
	profile, err := s.agentCallProfile(ctx, parent, input)
	if err != nil {
		return call, err
	}
	now := time.Now().UnixMilli()
	if quota := s.agentDelegationQuota(profile.Agent, profile.Model, profile.ModelProvider, now); quota.State == "exhausted" {
		return call, protocol.Reject("agent-quota-exhausted", profile.Name+" 的额度已用完")
	}
	if active >= 10 {
		return call, protocol.Reject("agent-call-limit", "请先等待已有委派完成")
	}
	readOnly := profile.Capability == "readOnly" || agentCallCallerReadOnly(parent)
	mode := delegatedAgentPermission(parent, profile, readOnly)
	if readOnly && profile.Agent == "antigravity" {
		return call, protocol.Reject("workspace-readonly", "该 Agent 无法在只读工作区运行")
	}
	if provider, _, err := s.modelProviderForStage(ctx, profile.ModelProvider, "", profile.Agent, true); err != nil {
		return call, err
	} else if provider != nil {
		if err := provider.validateOptions(profile.Agent, profile.Model, profile.Effort); err != nil {
			return call, err
		}
	}
	if workspace == "worktree" {
		if _, _, err := s.agentCallWorktreeSource(ctx, parent, readOnly); err != nil {
			return call, err
		}
	}
	revision := agentCallRecord{ID: uuid.NewString(), ParentID: parent.ID, ConversationID: uuid.NewString(), Profile: profile,
		Instruction: instruction, Ref: input.Ref, PermissionMode: mode, ReadOnly: readOnly, Workspace: workspace, State: "queued", CreatedAt: now}
	return s.saveAgentCall(ctx, revision)
}

func (s *Server) agentCallProfile(ctx context.Context, parent store.Conversation, input agentCallInput) (agentProfile, error) {
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return agentProfile{}, err
	}
	if input.ProfileID != nil {
		profiles, err := s.availableAgentProfiles(ctx, parent, settings.DisabledAgents)
		if err != nil {
			return agentProfile{}, err
		}
		for _, profile := range profiles {
			if profile.ID == *input.ProfileID {
				return profile, nil
			}
		}
	} else if len(parent.Profile) == 0 || string(parent.Profile) == "null" {
		now := time.Now().UnixMilli()
		targets, err := s.readyDelegationAgents(settings.DisabledAgents, now)
		if err != nil {
			return agentProfile{}, err
		}
		for _, target := range targets {
			if target.Agent != *input.Agent {
				continue
			}
			capability := "readOnly"
			if input.Capability != nil {
				capability = *input.Capability
			}
			if capability == "readOnly" && !target.ReadOnly {
				return agentProfile{}, invalid(target.Name + " 不能只读工作，需要修改文件时请指定 capability: develop")
			}
			return agentProfile{ID: uuid.NewString(), Name: target.Name, Agent: target.Agent, Model: input.Model,
				Effort: input.Effort, ModelProvider: target.ModelProvider, Capability: capability, Audience: "user",
				CallableProfiles: []string{}, CallableSquads: []string{}, CreatedAt: now, UpdatedAt: now}, nil
		}
	}
	return agentProfile{}, protocol.Reject("agent-call-forbidden", "此会话不能调用这个智能体")
}

func agentCallCallerReadOnly(parent store.Conversation) bool {
	mode := derefText(parent.ChatOptions.PermissionMode)
	return parent.WorkspaceReadOnly || parent.PlanOnly || mode == "plan" || mode == "readOnly"
}

func delegatedAgentPermission(parent store.Conversation, profile agentProfile, readOnly bool) string {
	if readOnly {
		return chatPermissionModes(profile.Agent, false, true, false)[0]
	}
	mode := derefText(parent.ChatOptions.PermissionMode)
	if profile.DelegationMode != nil {
		mode = *profile.DelegationMode
	} else if mode == "bypass" && !parent.AllowBypass {
		mode = "acceptEdits"
	}
	supported := chatPermissionModes(profile.Agent, false, false, true)
	if from := slices.Index(delegationModes, mode); from >= 0 {
		for _, candidate := range delegationModes[from:] {
			if slices.Contains(supported, candidate) {
				return candidate
			}
		}
	}
	return "ask"
}
