package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) runSquads() {
	defer close(s.squadWorkerDone)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if err := s.advanceSquadRuns(s.ctx); err != nil && s.ctx.Err() == nil {
			log.Printf("Squad runtime: %v", err)
		}
		if err := s.advanceSquadCalls(s.ctx); err != nil && s.ctx.Err() == nil {
			log.Printf("Squad calls: %v", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) advanceSquadRuns(ctx context.Context) error {
	rows, err := s.db.RunningSquadRuns(ctx)
	if err != nil {
		return err
	}
	for _, raw := range rows {
		var listed struct{ ID string }
		if err := json.Unmarshal(raw, &listed); err != nil {
			return err
		}
		s.squadLifecycle.Lock()
		err = s.advanceSquadRun(ctx, listed.ID)
		s.squadLifecycle.Unlock()
		if err != nil && ctx.Err() == nil {
			log.Printf("Squad run %s: %v", listed.ID, err)
		}
	}
	return ctx.Err()
}

func (s *Server) advanceSquadRun(ctx context.Context, id string) error {
	run, err := s.readSquadRun(ctx, id)
	if err != nil {
		return err
	}
	if run.StopPending {
		_, err := s.finalizeSquadStop(ctx, run)
		return err
	}
	if run.State != "running" {
		return nil
	}
	s.taskWrites.Lock()
	preparing := s.taskOperations[run.TaskID] != ""
	s.taskWrites.Unlock()
	if preparing {
		return nil
	}
	task, err := s.db.Task(ctx, run.TaskID)
	if err != nil {
		if rejectionReason(err) == "task-not-found" {
			_, err := s.stopSquadRun(ctx, id, true)
			return err
		}
		return err
	}
	if task.Status != protocol.Running {
		// A persisted run can precede a worktree or agent start interrupted by core shutdown.
		_, err := s.stopSquadRun(ctx, id, task.Status != protocol.Pending)
		return err
	}
	if run.LeaderConversationID == nil && task.ConversationID != nil {
		if _, err := s.squadRoster(ctx, encodeJSON(map[string]string{"id": *task.ConversationID})); err != nil {
			return err
		}
		run, err = s.readSquadRun(ctx, id)
		if err != nil {
			return err
		}
	}
	if run.LeaderConversationID == nil {
		_, err := s.stopSquadRun(ctx, id, false)
		return err
	}
	for _, work := range run.Works {
		if squadWorkActive(work) {
			if err := s.observeSquadWork(ctx, run, task, work); err != nil {
				return err
			}
		}
	}
	run, err = s.readSquadRun(ctx, id)
	if err != nil {
		return err
	}
	leader, err := s.squadChat(ctx, *run.LeaderConversationID)
	if err != nil {
		return err
	}
	if leader.ID == "" {
		_, err := s.stopSquadRun(ctx, id, false)
		return err
	}
	if delegationChatBusy(leader) {
		return s.setSquadWaiting(ctx, run.TaskID, squadChatAwaiting(leader) || slices.ContainsFunc(run.Works, squadWorkAwaiting))
	}
	if run.Summary != nil {
		return s.reviewSquadRun(ctx, leader, run)
	}
	if run.Delivery != nil || slices.ContainsFunc(run.Works, squadWorkNeedsDelivery) {
		return s.deliverSquadWork(ctx, task, run, leader)
	}
	if !slices.ContainsFunc(run.Works, func(work squadWorkRecord) bool { return work.State == "queued" }) {
		return s.setSquadWaiting(ctx, task.ID, slices.ContainsFunc(run.Works, squadWorkAwaiting) || !slices.ContainsFunc(run.Works, squadWorkActive))
	}
	if err := s.setSquadWaiting(ctx, task.ID, slices.ContainsFunc(run.Works, squadWorkAwaiting)); err != nil {
		return err
	}
	if leader.SessionID != nil {
		if err := s.stopConversationSession(ctx, leader.ID, stopIdleChat); err != nil {
			return err
		}
	}
	for _, candidate := range run.Works {
		if candidate.State != "queued" {
			continue
		}
		current, err := s.readSquadRun(ctx, id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(current.Works, func(other squadWorkRecord) bool {
			return squadWorkActive(other) && (other.MemberID == candidate.MemberID || other.Capability == "develop" && candidate.Capability == "develop")
		}) {
			continue
		}
		if err := s.startSquadWork(ctx, task, current, candidate); err != nil {
			return err
		}
	}
	return nil
}

func squadWorkAwaiting(work squadWorkRecord) bool { return work.State == "awaiting" }

func squadWorkNeedsDelivery(work squadWorkRecord) bool { return !work.open() && !work.Delivered }

func squadChatAwaiting(chat store.Conversation) bool {
	return chat.Chat != nil && (chat.Chat.Turn == "awaiting" || chat.Chat.Request != nil && chat.Chat.Request.Async)
}

func (s *Server) squadChat(ctx context.Context, id string) (store.Conversation, error) {
	chat, err := s.lookupDelegationChat(ctx, id)
	if err != nil || chat.SessionID == nil {
		return chat, err
	}
	if _, err := s.readyDaemon(ctx); err != nil {
		return store.Conversation{}, err
	}
	chat, err = s.lookupDelegationChat(ctx, id)
	return s.conversationView(chat), err
}

func (s *Server) setSquadWaiting(ctx context.Context, id string, waiting bool) error {
	changed, err := s.db.SetSquadWaiting(ctx, id, waiting)
	if err != nil || !changed {
		return err
	}
	task, err := s.db.Task(ctx, id)
	if err == nil {
		s.taskChanged(task)
	}
	return err
}

func (s *Server) startSquadWork(ctx context.Context, task protocol.Task, run squadRunRecord, work squadWorkRecord) error {
	member, found := squadMemberByID(run.Squad, work.MemberID)
	if !found {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("成员已不存在"))
	}
	if err := s.squadMemberAllowed(member); err != nil {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new(discussionFailure(err)))
	}
	capacity, err := s.agentCallCapacity(ctx, member.Agent, "")
	if err != nil || !capacity {
		return err
	}
	readOnly := work.Capability == "readOnly"
	if readOnly && member.Agent == "antigravity" {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("该智能体无法在只读工作区运行"))
	}
	id := uuid.NewString()
	if err := s.updateSquadWork(ctx, run.ID, work.ID, "starting", &id, nil, nil); err != nil {
		return err
	}
	options := taskChatOptions{PermissionMode: run.PermissionMode, Model: member.Model, Effort: member.Effort}
	if readOnly {
		options.PermissionMode = squadReadMode(member.Agent)
	}
	projects, references := squadWorkProjects(task)
	launch := store.ChatLaunch{ConversationID: id, SquadRunID: &run.ID, Agent: member.Agent, Title: member.Name,
		TitleLocked: true, WorkspaceReadOnly: readOnly, Projects: projects, References: references,
		ChatOptions: storedChatOptions(member.Agent, nil, options, run.AllowBypass && !readOnly)}
	if member.Profile != nil {
		launch.Profile, launch.ModelProvider = encodeJSON(member.Profile), member.Profile.ModelProvider
	}
	if len(projects) == 0 {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("任务没有可用的项目"))
	}
	launch.CWD = projects[0]
	if err = s.db.CreateConversation(ctx, launch, nil, nil); err == nil {
		_, _, readable := s.taskImageContext(task)
		if _, err = s.launchManagedChat(ctx, id, nil, "", run.ID, readable); err == nil {
			work.ConversationID = &id
			err = s.sendSquadWork(ctx, task, member, work)
		}
	}
	if err == nil {
		return s.updateSquadWork(ctx, run.ID, work.ID, "running", nil, nil, nil)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if stopErr := s.stopSquadConversation(ctx, id); stopErr != nil {
		return errors.Join(err, stopErr)
	}
	return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new(discussionFailure(err)))
}

func (s *Server) observeSquadWork(ctx context.Context, run squadRunRecord, task protocol.Task, work squadWorkRecord) error {
	if work.ConversationID == nil {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("成员启动中断，请重试工作"))
	}
	chat, err := s.squadChat(ctx, *work.ConversationID)
	if err != nil {
		return err
	}
	if chat.ID == "" {
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("成员会话已移除，请重试工作"))
	}
	if squadChatAwaiting(chat) {
		return s.updateSquadWork(ctx, run.ID, work.ID, "awaiting", nil, nil, nil)
	}
	if delegationChatBusy(chat) {
		return s.updateSquadWork(ctx, run.ID, work.ID, "running", nil, nil, nil)
	}
	page, err := s.conversationChatPage(ctx, conversationInput{ID: chat.ID})
	if err != nil {
		return err
	}
	sent := false
	for i, item := range page.Items {
		if item["id"] != "u:"+work.ref() {
			continue
		}
		sent = true
		for _, ended := range page.Items[i+1:] {
			if ended["id"] != "turn:"+work.ref() || ended["kind"] != "turn" {
				continue
			}
			reply, state := optionalText(turnReplyText(page.Items[i+1:], work.ref())), "failed"
			failure := chatStateText(ended["error"])
			if ended["state"] == "completed" && reply != nil {
				state, failure = "completed", nil
			} else if failure == nil {
				failure = new("成员没有返回完整结果")
			}
			if err := s.stopSquadConversation(ctx, chat.ID); err != nil {
				return err
			}
			return s.updateSquadWork(ctx, run.ID, work.ID, state, nil, reply, failure)
		}
		break
	}
	if chat.SessionID == nil {
		if err := s.stopAgentCallTerminals(ctx, chat.ID); err != nil {
			return err
		}
		return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("成员运行已中断，完成状态无法确认"))
	}
	if !sent {
		member, _ := squadMemberByID(run.Squad, work.MemberID)
		err := s.sendSquadWork(ctx, task, member, work)
		if rejectionReason(err) == "chat-starting" {
			if err := s.stopSquadConversation(ctx, chat.ID); err != nil {
				return err
			}
			return s.updateSquadWork(ctx, run.ID, work.ID, "failed", nil, nil, new("成员启动中断，请重试工作"))
		}
		return err
	}
	return nil
}

func squadWorkProjects(task protocol.Task) (projects, references []string) {
	for _, repo := range task.Repos {
		if repo.Reference {
			references = append(references, repo.Path)
		} else if repo.WorktreePath != nil {
			projects = append(projects, *repo.WorktreePath)
		} else {
			projects = append(projects, repo.Path)
		}
	}
	return projects, references
}

func (s *Server) sendSquadWork(ctx context.Context, task protocol.Task, member squadMember, work squadWorkRecord) error {
	projects, references := squadWorkProjects(task)
	if len(projects) == 0 {
		return protocol.Reject("missing-repo", "任务没有可用的项目")
	}
	dependencies, err := s.taskDependencies(ctx, task.DependsOn)
	if err != nil {
		return err
	}
	ws := taskWorkspace{CWD: projects[0], ExtraDirs: projects[1:], ReferenceDirs: references}
	role := member.Role
	if role == "" {
		role = member.Name
	}
	permission := "只读，只分析和审查，不能修改文件或运行会写入文件的命令"
	if work.Capability == "develop" {
		permission = "开发，可以按用户设定的权限修改代码和运行验证"
	}
	sections := taskPromptContext(task, ws, dependencies, false, s.previousTaskAttempt(ctx, task))
	if imageNote, _, _ := s.taskImageContext(task); imageNote != "" {
		sections = append(sections, imageNote)
	}
	var plan struct{ Markdown string }
	if json.Unmarshal(task.Plan, &plan) == nil && strings.TrimSpace(plan.Markdown) != "" {
		sections = append(sections, "已确认规划：\n"+strings.TrimSpace(plan.Markdown))
	}
	text := strings.Join([]string{
		"你是团队成员「" + member.Name + "」。职责：" + role + "。",
		"这次工作能力：" + permission + "。其他成员使用相同的任务 worktree。只完成队长分配的工作，不自行启动其他开发 Agent。",
		"完成后说明改动、验证结果和阻碍。需要权限或信息时使用正常审批与提问机制。",
		"工作指令：\n" + work.Instruction,
		"任务上下文：\n" + strings.Join(sections, "\n\n"),
	}, "\n\n")
	return s.sendDelegationTurn(ctx, store.Conversation{ID: derefText(work.ConversationID)}, text, work.ref())
}
