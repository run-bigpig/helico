package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"

	"helico/internal/fileops"
	"helico/internal/protocol"
)

func (s *Server) readSquadCall(ctx context.Context, id string) (squadCallRecord, error) {
	call := squadCallRecord{Images: []string{}}
	raw, err := s.db.SquadCall(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return call, protocol.Reject("squad-call-not-found", "团队调用不存在")
	}
	if err == nil {
		err = json.Unmarshal(raw, &call)
	}
	return call, err
}

func (s *Server) cancelSquadCall(ctx context.Context, parentID, callID string) (squadCallRecord, error) {
	call, err := s.readSquadCall(ctx, callID)
	if err != nil {
		return call, err
	}
	if call.ParentID != parentID {
		return call, protocol.Reject("squad-call-forbidden", "此会话不能管理这条团队委派")
	}
	if call.State == "cancelled" {
		return call, nil
	}
	_, err = s.performTaskOperation(ctx, call.TaskID, "tasks.cancel", map[string]json.RawMessage{"reason": encodeJSON("主会话取消了团队调用")})
	if err != nil && rejectionReason(err) != "task-cancelled" {
		return call, err
	}
	return s.updateSquadCall(ctx, call.ID, func(current *squadCallRecord) bool {
		if current.State == "cancelled" {
			return false
		}
		current.State, current.Error = "cancelled", new("团队任务已取消")
		current.Version++
		return true
	})
}

func (s *Server) updateSquadCall(ctx context.Context, id string, edit func(*squadCallRecord) bool) (squadCallRecord, error) {
	s.squadCallWrites.Lock()
	defer s.squadCallWrites.Unlock()
	call, err := s.readSquadCall(ctx, id)
	if err == nil && edit(&call) {
		return s.saveSquadCall(ctx, call)
	}
	return call, err
}

func (s *Server) advanceSquadCalls(ctx context.Context) error {
	calls, err := s.readSquadCalls(ctx, "")
	if err != nil {
		return err
	}
	for _, call := range calls {
		if err := s.advanceSquadCall(ctx, call); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("Squad call %s: %v", call.ID, err)
		}
	}
	return nil
}

func (s *Server) advanceSquadCall(ctx context.Context, call squadCallRecord) error {
	task, err := s.db.Task(ctx, call.TaskID)
	if rejectionReason(err) == "task-not-found" {
		return s.endSquadCall(ctx, call.ID, "failed", "团队任务已删除")
	}
	if err != nil {
		return err
	}
	if task.Status == protocol.Abandoned {
		return s.endSquadCall(ctx, call.ID, "cancelled", "团队任务已取消")
	}
	run, err := s.latestSquadRun(ctx, call.TaskID)
	if err != nil {
		return err
	}
	if run == nil {
		if task.Status == protocol.Pending && (call.State == "queued" || call.State == "starting") {
			return s.startSquadCall(ctx, call, task)
		}
		return nil
	}
	switch run.State {
	case "cancelled":
		return s.endSquadCall(ctx, call.ID, "cancelled", "团队任务已取消")
	case "review":
		if call.State == "review" && derefText(call.RunID) == run.ID {
			return nil
		}
		outcomes, err := s.squadCallOutcomes(ctx, call, task)
		if err != nil {
			return err
		}
		result := []string{derefText(run.Summary)}
		for _, entry := range outcomes {
			tree := &agentCallWorktree{Dir: entry.Dir, Branch: entry.Branch, Base: entry.Base, Outcome: entry.Outcome}
			result = append(result, describeAgentCallWorktreeOutcome(tree))
		}
		_, err = s.updateSquadCall(ctx, call.ID, func(current *squadCallRecord) bool {
			if current.State == "cancelled" {
				return false
			}
			current.State, current.RunID = "review", &run.ID
			current.Result, current.Error, current.Outcomes = optionalText(strings.Join(result, "\n\n")), nil, outcomes
			current.Version++
			return true
		})
		return err
	case "running", "paused":
		if run.State == "paused" && call.State == "failed" {
			return nil
		}
		state := run.State
		if state == "running" && task.AwaitingInput {
			state = "awaiting"
		}
		_, err = s.updateSquadCall(ctx, call.ID, func(current *squadCallRecord) bool {
			if current.State == "cancelled" || current.State == state && derefText(current.RunID) == run.ID {
				return false
			}
			current.State, current.RunID, current.Error = state, &run.ID, nil
			return true
		})
		return err
	}
	return nil
}

func (s *Server) endSquadCall(ctx context.Context, id, state, message string) error {
	_, err := s.updateSquadCall(ctx, id, func(current *squadCallRecord) bool {
		if current.State == state && derefText(current.Error) == message {
			return false
		}
		current.State, current.Error = state, &message
		current.Version++
		return true
	})
	return err
}

func (s *Server) startSquadCall(ctx context.Context, call squadCallRecord, task protocol.Task) error {
	leader, found := squadMemberByID(call.Squad, call.Squad.LeaderID)
	if !found {
		return s.endSquadCall(ctx, call.ID, "failed", "团队没有可用队长")
	}
	capacity, err := s.agentCallCapacity(ctx, leader.Agent, derefText(task.ConversationID))
	if err != nil || !capacity {
		return err
	}
	parent, err := s.lookupDelegationChat(ctx, call.ParentID)
	if err != nil {
		return err
	}
	mode := call.PermissionMode
	if parent.ID != "" && parent.ArchivedAt == nil {
		if agentCallCallerReadOnly(parent) {
			return s.endSquadCall(ctx, call.ID, "failed", "主会话现在只允许读取，不能启动开发团队")
		}
		mode = squadCallMode(parent, call.Squad, mode, call.AllowBypass)
		if mode == "" {
			return s.endSquadCall(ctx, call.ID, "failed", "团队不支持当前授权范围内的权限模式")
		}
	}
	call, err = s.updateSquadCall(ctx, call.ID, func(current *squadCallRecord) bool {
		if current.State != "queued" {
			return false
		}
		current.State = "starting"
		return true
	})
	if err != nil || call.State != "starting" {
		return err
	}
	fields := map[string]json.RawMessage{"squadId": encodeJSON(call.Squad.ID),
		"permissionMode": encodeJSON(mode), "allowBypass": encodeJSON(call.AllowBypass && mode == "bypass")}
	_, err = s.performTaskOperation(ctx, task.ID, "squads.start", fields)
	switch rejectionReason(err) {
	case "run-in-progress", "agent-capacity":
		return nil
	}
	if err != nil && ctx.Err() == nil {
		return s.endSquadCall(ctx, call.ID, "failed", discussionFailure(err))
	}
	return err
}

func (s *Server) squadCallWorktreeStarts(ctx context.Context, call squadCallRecord, task protocol.Task) (map[string]string, error) {
	pinned := make(map[string]string, len(task.Repos))
	for _, repo := range task.Repos {
		position := slices.IndexFunc(call.Sources, func(source squadCallSource) bool {
			return source.Reference == repo.Reference && fileops.SameDirectory(source.Path, repo.Path)
		})
		if position < 0 {
			return nil, protocol.Reject("squad-source-changed", "任务的项目已改变，请重新发起团队调用")
		}
		if repo.Reference {
			continue
		}
		base := derefText(call.Sources[position].Base)
		if repo.WorktreePath == nil {
			head, err := committedAgentCallHead(ctx, repo.Path)
			if err != nil {
				return nil, err
			}
			if head != base {
				return nil, protocol.Reject("squad-source-changed", repo.Path+" 的提交已改变，请重新发起团队调用")
			}
		}
		pinned[repo.Path] = base
	}
	if len(pinned) == 0 || len(task.Repos) != len(call.Sources) {
		return nil, protocol.Reject("squad-source-changed", "任务的项目已改变，请重新发起团队调用")
	}
	return pinned, nil
}

func (s *Server) squadCallOutcomes(ctx context.Context, call squadCallRecord, task protocol.Task) ([]squadCallOutcome, error) {
	outcomes := []squadCallOutcome{}
	for _, repo := range task.Repos {
		if repo.Reference {
			continue
		}
		index := slices.IndexFunc(call.Sources, func(source squadCallSource) bool { return source.Path == repo.Path && !source.Reference })
		if index < 0 || call.Sources[index].Base == nil || repo.WorktreePath == nil || repo.Branch == nil {
			return nil, protocol.Reject("squad-workspace-missing", "团队工作区或固定起点已丢失")
		}
		entry := squadCallOutcome{Source: repo.Path, Dir: *repo.WorktreePath, Branch: *repo.Branch, Base: *call.Sources[index].Base}
		entry.Outcome = readAgentCallWorktreeOutcome(ctx, &agentCallWorktree{Dir: entry.Dir, Base: entry.Base})
		outcomes = append(outcomes, entry)
	}
	return outcomes, nil
}
