package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type squadCallRecord struct {
	ID               string             `json:"id"`
	ParentID         string             `json:"parentId"`
	TaskID           string             `json:"taskId"`
	Ref              string             `json:"ref"`
	Squad            squadRecord        `json:"squad"`
	Instruction      string             `json:"instruction"`
	Images           []string           `json:"images"`
	Sources          []squadCallSource  `json:"sources"`
	PermissionMode   string             `json:"permissionMode"`
	AllowBypass      bool               `json:"allowBypass"`
	RunID            *string            `json:"runId"`
	State            string             `json:"state"`
	Result           *string            `json:"result"`
	Error            *string            `json:"error"`
	Version          int                `json:"version"`
	DeliveredVersion int                `json:"deliveredVersion"`
	Outcomes         []squadCallOutcome `json:"outcomes"`
	CreatedAt        int64              `json:"createdAt"`
	UpdatedAt        int64              `json:"updatedAt"`
}

type squadCallSource struct {
	Path      string  `json:"path"`
	Base      *string `json:"base"`
	Reference bool    `json:"reference"`
}

type squadCallOutcome struct {
	Source  string                    `json:"source"`
	Dir     string                    `json:"dir"`
	Branch  string                    `json:"branch"`
	Base    string                    `json:"base"`
	Outcome *agentCallWorktreeOutcome `json:"outcome"`
}

type squadCallTarget struct {
	Squad          squadRecord        `json:"squad"`
	Reason         *string            `json:"reason"`
	PermissionMode *string            `json:"permissionMode"`
	Quotas         []squadMemberQuota `json:"quotas"`
}

type squadMemberQuota struct {
	MemberID string          `json:"memberId"`
	Quota    delegationQuota `json:"quota"`
}

func (call squadCallRecord) open() bool {
	return call.State != "review" && call.State != "failed" && call.State != "cancelled"
}

func (s *Server) readSquadCalls(ctx context.Context, parentID string) ([]squadCallRecord, error) {
	rows, err := s.db.SquadCalls(ctx, parentID)
	if err != nil {
		return nil, err
	}
	calls := make([]squadCallRecord, len(rows))
	for index, row := range rows {
		calls[index].Images = []string{}
		if err := json.Unmarshal(row, &calls[index]); err != nil {
			return nil, err
		}
	}
	return calls, nil
}

func (s *Server) squadCallForTask(ctx context.Context, taskID string) (*squadCallRecord, error) {
	raw, err := s.db.SquadCallForTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	call := squadCallRecord{Images: []string{}}
	err = json.Unmarshal(raw, &call)
	return &call, err
}

func (s *Server) saveSquadCall(ctx context.Context, call squadCallRecord) (squadCallRecord, error) {
	call.UpdatedAt = time.Now().UnixMilli()
	if err := s.db.SaveSquadCall(ctx, call.ID, encodeJSON(call)); err != nil {
		return call, err
	}
	s.broadcast("squadCalls.changed", map[string]any{"call": call})
	s.broadcastConversation(ctx, call.ParentID)
	s.wakeAgentDelegation()
	return call, nil
}

func (s *Server) squadCallsRPC(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		ID, SquadID, CallID, Instruction, Ref string
		Images                                []string
		Read                                  bool
	}
	var fields map[string]json.RawMessage
	var err error
	switch method {
	case "squadCalls.list":
		input.ID, input.Read, err = parseDelegationList(raw)
	case "squadCalls.targets":
		var query conversationInput
		query, err = parseConversationQuery(raw, false)
		input.ID = query.ID
	default:
		fields, err = object(raw)
		if err != nil || json.Unmarshal(raw, &input) != nil || !channelUUID(input.ID) {
			return nil, invalid("expected a conversation ID")
		}
	}
	if err != nil {
		return nil, err
	}
	if method == "squadCalls.cancel" {
		if !channelUUID(input.CallID) {
			return nil, invalid("expected a squad call ID")
		}
		return s.cancelSquadCall(s.ctx, input.ID, input.CallID)
	}
	parent, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if method == "squadCalls.targets" {
		return s.squadCallTargets(ctx, parent)
	}
	s.squadCallWrites.Lock()
	defer s.squadCallWrites.Unlock()
	calls, err := s.readSquadCalls(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if method == "squadCalls.list" {
		for index, call := range calls {
			if input.Read && call.Version > call.DeliveredVersion {
				call.DeliveredVersion = call.Version
				calls[index], err = s.saveSquadCall(ctx, call)
				if err != nil {
					return nil, err
				}
			}
		}
		return calls, nil
	}
	instruction := strings.TrimSpace(input.Instruction)
	if !channelUUID(input.SquadID) || instruction == "" || textLength(instruction) > 20000 ||
		input.Ref == "" || textLength(input.Ref) > 200 || len(input.Images) > maxTaskImages || string(fields["images"]) == "null" {
		return nil, invalid("invalid squad call")
	}
	return s.dispatchSquadCall(ctx, parent, calls, input.SquadID, instruction, input.Ref, input.Images)
}

func (s *Server) squadCallTargets(ctx context.Context, parent store.Conversation) ([]squadCallTarget, error) {
	targets := []squadCallTarget{}
	allowed, err := s.canDelegate(ctx, parent)
	if err != nil || !allowed {
		return targets, err
	}
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return nil, err
	}
	var profile *agentProfile
	if len(parent.Profile) > 0 && string(parent.Profile) != "null" {
		value, err := readAgentProfile(parent.Profile)
		if err != nil {
			return nil, err
		}
		profile = &value
	}
	rows, err := s.db.Squads(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	for _, raw := range rows {
		var saved squadRecord
		if err := json.Unmarshal(raw, &saved); err != nil {
			return nil, err
		}
		if saved.ArchivedAt != nil || profile != nil && !slices.Contains(profile.CallableSquads, saved.ID) {
			continue
		}
		target := squadCallTarget{Squad: saved, Quotas: []squadMemberQuota{}}
		resolved := saved
		resolved.Members = slices.Clone(saved.Members)
		if err := s.resolveSquadProfiles(ctx, &resolved); err == nil {
			target.Squad = resolved
		} else {
			target.Reason = new(discussionFailure(err))
		}
		if agentCallCallerReadOnly(parent) {
			target.Reason = new("当前会话只能规划或读取，不能启动开发团队")
		}
		for _, member := range target.Squad.Members {
			if slices.Contains(settings.DisabledAgents, member.Agent) {
				target.Reason = new("团队成员使用的Agent已停用")
			}
		}
		mode := squadCallMode(parent, target.Squad, "bypass", parent.AllowBypass)
		if mode == "" {
			target.Reason = new("团队成员不支持当前授权范围内的权限模式")
		}
		for _, member := range target.Squad.Members {
			quota := s.squadMemberQuota(member, now)
			target.Quotas = append(target.Quotas, squadMemberQuota{MemberID: member.ID, Quota: quota})
			if member.ID == target.Squad.LeaderID && quota.State == "exhausted" {
				target.Reason = new("队长的额度已用完")
			}
		}
		if target.Reason == nil {
			target.PermissionMode = &mode
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func (s *Server) squadMemberQuota(member squadMember, now int64) delegationQuota {
	var provider *string
	if member.Profile != nil {
		provider = member.Profile.ModelProvider
	}
	return s.agentDelegationQuota(member.Agent, member.Model, provider, now)
}

func (s *Server) squadMemberAllowed(member squadMember) error {
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return err
	}
	if slices.Contains(settings.DisabledAgents, member.Agent) {
		return protocol.Reject("agent-disabled", "成员使用的Agent已停用")
	}
	if s.squadMemberQuota(member, time.Now().UnixMilli()).State == "exhausted" {
		return protocol.Reject("agent-quota-exhausted", member.Name+" 的额度已用完，请改派其他成员或等待额度恢复")
	}
	return nil
}

func squadCallMode(parent store.Conversation, squad squadRecord, strongest string, allowBypass bool) string {
	requested := derefText(parent.ChatOptions.PermissionMode)
	if requested == "bypass" && !parent.AllowBypass {
		requested = "acceptEdits"
	}
	from := slices.Index(delegationModes, requested)
	if from < 0 {
		from = len(delegationModes) - 1
	}
	from = max(from, slices.Index(delegationModes, strongest))
	for _, mode := range delegationModes[from:] {
		if validateSquadMode(squad, mode, allowBypass && parent.AllowBypass) == nil {
			return mode
		}
	}
	return ""
}

func (s *Server) dispatchSquadCall(ctx context.Context, parent store.Conversation, calls []squadCallRecord,
	squadID, instruction, ref string, images []string) (squadCallRecord, error) {
	active := 0
	for _, call := range calls {
		if call.Ref == ref {
			if call.Squad.ID == squadID && call.Instruction == instruction && slices.Equal(call.Images, images) {
				return call, nil
			}
			return squadCallRecord{}, invalid("调用引用已经用于其他团队工作")
		}
		if call.open() {
			active++
		}
	}
	targets, err := s.squadCallTargets(ctx, parent)
	if err != nil {
		return squadCallRecord{}, err
	}
	index := slices.IndexFunc(targets, func(target squadCallTarget) bool { return target.Squad.ID == squadID })
	if index == -1 {
		return squadCallRecord{}, protocol.Reject("squad-call-forbidden", "当前会话不能调用这个团队")
	}
	target := targets[index]
	if target.PermissionMode == nil {
		return squadCallRecord{}, protocol.Reject("squad-call-forbidden", derefText(target.Reason))
	}
	rows, _, err := s.db.AgentCalls(ctx, parent.ID, false)
	if err != nil {
		return squadCallRecord{}, err
	}
	for _, raw := range rows {
		call, err := decodeAgentCall(raw)
		if err != nil {
			return squadCallRecord{}, err
		}
		if call.open() {
			active++
		}
	}
	if active >= 10 {
		return squadCallRecord{}, protocol.Reject("agent-call-limit", "请先等待已有委派完成")
	}
	sources, err := s.squadCallSources(ctx, parent)
	if err != nil {
		return squadCallRecord{}, err
	}
	refs := make([]map[string]string, 0, len(images))
	for _, id := range images {
		refs = append(refs, map[string]string{"id": id, "name": ""})
	}
	attachments, err := s.resolveTaskImages(encodeJSON(refs), false)
	if err != nil {
		return squadCallRecord{}, err
	}
	leader, found := squadMemberByID(target.Squad, target.Squad.LeaderID)
	if !found {
		return squadCallRecord{}, protocol.Reject("squad-leader-read-only", "团队没有可用队长")
	}
	at := time.Now().UnixMilli()
	if images == nil {
		images = []string{}
	}
	call := squadCallRecord{ID: uuid.NewString(), ParentID: parent.ID, TaskID: uuid.NewString(), Ref: ref,
		Squad: target.Squad, Instruction: instruction, Images: images, Sources: sources, PermissionMode: *target.PermissionMode,
		AllowBypass: *target.PermissionMode == "bypass" && parent.AllowBypass, State: "queued", Outcomes: []squadCallOutcome{},
		CreatedAt: at, UpdatedAt: at}
	title, _, _ := strings.Cut(instruction, "\n")
	task := protocol.Task{ID: call.TaskID, Title: protocol.ClipText(title, 100), Details: instruction,
		Agent: &leader.Agent, SquadID: &call.Squad.ID, Images: encodeJSON(attachments)}
	for _, source := range sources {
		task.Repos = append(task.Repos, protocol.TaskRepo{Path: source.Path, Reference: source.Reference})
	}
	task, err = s.db.CreateSquadCallTask(ctx, task, call.ID, call.ParentID, call.Ref, encodeJSON(call))
	if err == nil {
		s.taskChanged(task)
		s.broadcast("squadCalls.changed", map[string]any{"call": call})
		s.broadcastConversation(ctx, call.ParentID)
	}
	return call, err
}

func (s *Server) squadCallSources(ctx context.Context, parent store.Conversation) ([]squadCallSource, error) {
	var projects, references []string
	_ = json.Unmarshal(parent.ProjectPaths, &projects)
	_ = json.Unmarshal(parent.ReferencePaths, &references)
	var sources []squadCallSource
	var roots []workspaceRepo
	for _, project := range projects {
		if slices.ContainsFunc(references, func(ref string) bool { return fileops.SameDirectory(ref, project) }) {
			continue
		}
		top := git.Root(ctx, project)
		if top == "" {
			return nil, protocol.Reject("worktree-not-git", project+" 不是 Git 项目，不能创建独立团队工作区")
		}
		if slices.ContainsFunc(roots, func(repo workspaceRepo) bool { return fileops.SameDirectory(repo.top, top) }) {
			return nil, protocol.Reject("repo-duplicate", "多个可写目录指向同一 Git 仓库")
		}
		head, err := committedAgentCallHead(ctx, project)
		if err != nil {
			return nil, err
		}
		sources = append(sources, squadCallSource{Path: project, Base: &head})
		roots = append(roots, workspaceRepo{top: top})
	}
	if len(roots) == 0 {
		return nil, protocol.Reject("missing-repo", "请先为会话选择可写的 Git 项目")
	}
	if _, err := s.requireTrustedSetups(roots); err != nil {
		return nil, err
	}
	for _, ref := range references {
		sources = append(sources, squadCallSource{Path: ref, Reference: true})
	}
	return sources, nil
}
