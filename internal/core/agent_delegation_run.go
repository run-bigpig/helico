package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) wakeAgentDelegation() {
	select {
	case s.agentDelegation.wake <- struct{}{}:
	default:
	}
}

func (s *Server) StartAgentDelegation() {
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	if s.agentDelegation.started || s.ctx.Err() != nil {
		return
	}
	s.agentDelegation.started = true
	go s.runAgentDelegation()
}

func (s *Server) runAgentDelegation() {
	defer close(s.agentDelegation.done)
	s.wakeAgentDelegation()
	var retry <-chan time.Time
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
			return
		case <-retry:
		case <-s.agentDelegation.wake:
		}
		s.agentDelegation.mu.Lock()
		pending, err := s.advanceAgentDelegation(s.ctx)
		s.agentDelegation.mu.Unlock()
		if err != nil && s.ctx.Err() == nil {
			log.Printf("Agent delegation: %v", err)
		}
		retry = nil
		if pending || err != nil {
			retry = time.After(2 * time.Second)
		}
	}
}

func (s *Server) advanceAgentDelegation(ctx context.Context) (bool, error) {
	rows, err := s.db.PendingAgentCalls(ctx, true)
	if err != nil {
		return true, err
	}
	callsByParent := make(map[string][]agentCallRecord)
	var parents []string
	for _, raw := range rows {
		call, err := decodeAgentCall(raw)
		if err != nil {
			return true, err
		}
		if _, found := callsByParent[call.ParentID]; !found {
			parents = append(parents, call.ParentID)
		}
		callsByParent[call.ParentID] = append(callsByParent[call.ParentID], call)
	}
	deliveryParents, err := s.db.AdditionalDelegationParents(ctx)
	if err != nil {
		return true, err
	}
	for _, parent := range deliveryParents {
		if _, found := callsByParent[parent]; !found {
			parents = append(parents, parent)
		}
	}
	for _, parent := range parents {
		if err := s.advanceAgentCallsForParent(ctx, parent, callsByParent[parent]); err != nil {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			log.Printf("Agent delegation for %s: %v", parent, err)
		}
	}
	return len(rows) > 0 || len(deliveryParents) > 0, nil
}

func (s *Server) advanceAgentCallsForParent(ctx context.Context, id string, calls []agentCallRecord) error {
	parent, err := s.lookupDelegationChat(ctx, id)
	if err != nil {
		return err
	}
	if parent.ID == "" || parent.ArchivedAt != nil {
		return s.cancelAgentCallsForParent(ctx, id)
	}
	if parent.TaskID != nil && len(calls) != 0 {
		task, err := s.db.Task(ctx, *parent.TaskID)
		if err != nil {
			return err
		}
		if task.Status == protocol.Abandoned {
			return s.cancelAgentCallsForParent(ctx, id)
		}
	}
	for _, call := range calls {
		if call.open() && call.State != "queued" {
			if err := s.advanceRunningAgentCall(ctx, parent, call); err != nil {
				return err
			}
		}
	}
	for _, call := range calls {
		if call.State == "queued" {
			if err := s.startQueuedAgentCall(ctx, parent, call); err != nil {
				return err
			}
		}
	}
	return s.deliverAgentCallResults(ctx, id)
}

// The caller holds the delegation lock until the parent has been updated.
func (s *Server) cancelAgentCallsForParent(ctx context.Context, id string) error {
	rows, _, err := s.db.AgentCalls(ctx, id, false)
	if err != nil {
		return err
	}
	for _, row := range rows {
		call, err := decodeAgentCall(row)
		if err != nil {
			return err
		}
		if call.open() {
			if err := s.stopAgentCall(ctx, call); err != nil {
				return err
			}
			call.Delivered = true
			if _, err := s.endAgentCall(ctx, call, "cancelled", nil, call.Error); err != nil {
				return err
			}
		} else if !call.Delivered {
			call.Delivered = true
			if _, err := s.saveAgentCall(ctx, call); err != nil {
				return err
			}
		}
	}
	return s.db.DeleteDelegationDelivery(ctx, id)
}

func (s *Server) lookupDelegationChat(ctx context.Context, id string) (store.Conversation, error) {
	c, err := s.db.Conversation(ctx, id)
	if rejectionReason(err) == "conversation-not-found" {
		return store.Conversation{}, nil
	}
	return c, err
}

func (s *Server) advanceRunningAgentCall(ctx context.Context, parent store.Conversation, call agentCallRecord) error {
	child, err := s.lookupDelegationChat(ctx, call.ConversationID)
	if err != nil {
		return err
	}
	if child.ID == "" {
		_, err := s.endAgentCall(ctx, call, "failed", nil, new(agentCallNotStarted))
		return err
	}
	if child.SessionID != nil {
		if _, err := s.readyDaemon(ctx); err != nil {
			return err
		}
		child, err = s.db.Conversation(ctx, child.ID)
		if err != nil {
			return err
		}
	}
	child = s.conversationView(child)
	if child.Chat != nil && (child.Chat.Turn == "awaiting" || child.Chat.Request != nil && child.Chat.Request.Async) {
		return s.setAgentCallRunningState(ctx, call, "awaiting")
	}
	if delegationChatBusy(child) {
		return s.setAgentCallRunningState(ctx, call, "running")
	}

	stages, err := s.db.Stages(ctx, child.ID)
	if err != nil {
		return err
	}
	ref := call.turnRef()
	sent := false
	for _, stage := range slices.Backward(stages) {
		items, err := s.stageChatItems(ctx, stage)
		if err != nil {
			return err
		}
		for index, item := range items {
			if item["id"] == "u:"+ref {
				sent = true
				reply := turnReplyText(items[index+1:], ref)
				for _, item := range items[index+1:] {
					if item["id"] != "turn:"+ref || item["kind"] != "turn" {
						continue
					}
					if err := s.stopAgentCall(ctx, call); err != nil {
						return err
					}
					state, _ := item["state"].(string)
					result := optionalText(reply)
					failure := chatStateText(item["error"])
					switch {
					case state == "completed" && result != nil:
						_, err = s.endAgentCall(ctx, call, "completed", result, nil)
					case state == "completed":
						_, err = s.endAgentCall(ctx, call, "failed", nil, new("没有返回结果"))
					default:
						if failure == nil {
							failure = &state
						}
						_, err = s.endAgentCall(ctx, call, "failed", result, failure)
					}
					return err
				}
				break
			}
		}
		if sent {
			break
		}
	}
	if !sent && child.SessionID != nil {
		return s.sendAgentCall(ctx, parent, call, child)
	}
	if child.SessionID == nil {
		if err := s.stopAgentCall(ctx, call); err != nil {
			return err
		}
		_, err = s.endAgentCall(ctx, call, "failed", nil, new("运行已中断，完成状态无法确认"))
		return err
	}
	return nil
}

func (s *Server) setAgentCallRunningState(ctx context.Context, call agentCallRecord, state string) error {
	if call.State == state {
		return nil
	}
	call.State = state
	_, err := s.saveAgentCall(ctx, call)
	return err
}

func (s *Server) startQueuedAgentCall(ctx context.Context, parent store.Conversation, call agentCallRecord) error {
	current, err := s.db.Conversation(ctx, parent.ID)
	if err != nil || current.ArchivedAt != nil {
		return err
	}
	parent = s.conversationView(current)
	if !call.ReadOnly && agentCallCallerReadOnly(parent) {
		_, err := s.endAgentCall(ctx, call, "failed", nil, new("主会话现在只读，不能继续会修改文件的委派"))
		return err
	}
	if call.Workspace == "shared" && !call.ReadOnly {
		if delegationChatBusy(parent) {
			return s.waitAgentCall(ctx, call, "parent")
		}
		blocked, err := s.agentCallWriterBusy(ctx, parent, call.ID)
		if err != nil {
			return err
		}
		if blocked {
			return s.waitAgentCall(ctx, call, "writer")
		}
	}
	capacity, err := s.agentCallCapacity(ctx, call.Profile.Agent, "")
	if err != nil {
		return err
	}
	if !capacity {
		withoutParent, err := s.agentCallCapacity(ctx, call.Profile.Agent, parent.ID)
		if err != nil {
			return err
		}
		if delegationChatBusy(parent) && withoutParent {
			return s.waitAgentCall(ctx, call, "parent")
		}
		return s.waitAgentCall(ctx, call, "capacity")
	}
	if call.Workspace == "worktree" {
		ready, err := s.prepareAgentCallWorktree(ctx, parent, &call)
		if err != nil || !ready {
			return err
		}
	}
	call.State = "starting"
	call, err = s.saveAgentCall(ctx, call)
	if err != nil {
		return err
	}
	child, err := s.openAgentCallChat(ctx, parent, call)
	if err == nil && delegationChatBusy(child) {
		return nil
	}
	if err == nil {
		err = s.sendAgentCall(ctx, parent, call, child)
		if err == nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.stopAgentCall(ctx, call); err != nil {
		return err
	}
	_, saveErr := s.endAgentCall(ctx, call, "failed", nil, new(discussionFailure(err)))
	return saveErr
}

func (s *Server) waitAgentCall(ctx context.Context, call agentCallRecord, waiting string) error {
	if derefText(call.Waiting) == waiting {
		return nil
	}
	call.Waiting = &waiting
	_, err := s.saveAgentCall(ctx, call)
	return err
}

func (s *Server) openAgentCallChat(ctx context.Context, parent store.Conversation, call agentCallRecord) (store.Conversation, error) {
	release, err := s.lockConversationLaunches([]string{call.ConversationID})
	if err != nil {
		return store.Conversation{}, err
	}
	defer release()
	if err := s.ensureAgentCallConversation(ctx, parent, call); err != nil {
		return store.Conversation{}, err
	}
	return s.launchManagedChat(ctx, call.ConversationID, nil, call.ID, "", nil)
}

func (s *Server) ensureAgentCallConversation(ctx context.Context, parent store.Conversation, call agentCallRecord) error {
	child, err := s.lookupDelegationChat(ctx, call.ConversationID)
	if err != nil {
		return err
	}
	if child.ID == "" {
		if call.Attempt != 0 {
			return protocol.Reject("agent-call-resume-gone", "这项委派的子会话已不在")
		}
		projects := delegationRoots(parent)
		if call.Worktree != nil {
			projects = []string{call.Worktree.Dir}
		}
		var references []string
		_ = json.Unmarshal(parent.ReferencePaths, &references)
		profile := call.Profile
		launch := store.ChatLaunch{ConversationID: call.ConversationID, Agent: profile.Agent, Title: profile.Name,
			TitleLocked: true, CWD: projects[0], Projects: projects, References: references,
			ModelProvider: profile.ModelProvider, Profile: encodeJSON(profile), ParentConversationID: &parent.ID,
			AgentCallID: &call.ID, WorkspaceReadOnly: call.ReadOnly, ChatOptions: storedChatOptions(profile.Agent, nil,
				taskChatOptions{PermissionMode: call.PermissionMode, Model: profile.Model, Effort: profile.Effort}, call.PermissionMode == "bypass")}
		starts := make(map[string]string)
		for _, project := range projects {
			if head := git.Commit(ctx, project, "HEAD"); head != "" {
				starts[project] = head
			}
		}
		return s.db.CreateConversation(ctx, launch, starts, nil)
	}
	if derefText(child.ParentConversationID) != parent.ID || derefText(child.AgentCallID) != call.ID {
		return protocol.Reject("agent-call-forbidden", "委派与子会话不匹配")
	}
	return nil
}

func delegationChatBusy(c store.Conversation) bool {
	return c.Starting || c.Chat != nil && (c.Chat.Turn == "running" || c.Chat.Turn == "awaiting")
}

func (s *Server) sendAgentCall(ctx context.Context, parent store.Conversation, call agentCallRecord, child store.Conversation) error {
	text := "这是一个由主会话委派的子任务。仅完成以下工作，返回具体结果、证据和验证情况。需要用户批准的操作仍通过正常审批处理。不要继续委派，也不要把后续事项记进用户待办；交给主会话汇总。"
	if tree := call.Worktree; tree != nil {
		text += fmt.Sprintf("\n\n你在独立的 worktree 里工作：目录 %q，分支 %q，起点 %s。结束前把改动提交到该分支，不要 push、合并或切换分支。结果中列出提交和未提交文件。", tree.Dir, tree.Branch, tree.Base)
		if len(tree.SetupFailures) != 0 {
			text += "\n\n项目的 setup 没有全部成功，先处理：\n" + strings.Join(tree.SetupFailures, "\n")
		}
	}
	text += "\n\n" + call.Instruction
	if from := call.ResumedFrom; from != nil {
		reason := "被取消"
		if from.State == "failed" {
			reason = "中断（" + derefText(from.Error) + "）"
		}
		since := "请从中断处继续。"
		if from.TurnsSince > 0 {
			since = fmt.Sprintf("中断后主会话又进行了 %d 轮，先检查项目当前状态，再从中断处继续，保留其他人的改动。", from.TurnsSince)
		}
		prefix := "你之前的工作" + reason + "了。" + since
		if from.Note != nil {
			prefix += "\n\n用户补充：" + *from.Note
		}
		text = prefix + "\n\n原任务如下：\n\n" + text
	}
	if err := s.sendDelegationTurn(ctx, child, text, call.turnRef()); err != nil {
		return err
	}
	return s.setAgentCallRunningState(ctx, call, "running")
}

func (s *Server) sendDelegationTurn(ctx context.Context, c store.Conversation, text, ref string) error {
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	c, err = s.db.Conversation(ctx, c.ID)
	if err != nil {
		return err
	}
	if c.SessionID == nil || c.ArchivedAt != nil {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	value, found := s.chatSessions.Load(*c.SessionID)
	if !found {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	defer stage.mu.Unlock()
	return s.sendChatMessage(ctx, conn, stage, c, conversationInput{ID: c.ID, Text: text, Ref: ref})
}

func (s *Server) stopAgentCall(ctx context.Context, call agentCallRecord) error {
	if cancel := s.agentDelegation.setups[call.ID]; cancel != nil {
		cancel()
	}
	child, err := s.lookupDelegationChat(ctx, call.ConversationID)
	if err != nil || child.ID == "" {
		return err
	}
	if child.SessionID != nil {
		if err := s.stopConversationSession(ctx, child.ID, stopAnyChat); err != nil {
			return err
		}
	}
	return s.stopAgentCallTerminals(ctx, child.ID)
}

func (s *Server) stopAgentCallTerminals(ctx context.Context, child string) error {
	terms, err := s.db.Terminals(ctx)
	if err != nil {
		return err
	}
	for _, terminal := range terms {
		if derefText(terminal.ConversationID) != child {
			continue
		}
		conn, err := s.sessionDaemon(ctx)
		if err != nil {
			return err
		}
		if err := s.closeTerminal(ctx, conn, terminal.SessionID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) endAgentCall(ctx context.Context, call agentCallRecord, state string, result, reason *string) (agentCallRecord, error) {
	call.State, call.Result, call.Error, call.EndedAt = state, result, reason, new(time.Now().UnixMilli())
	if tree := call.Worktree; tree != nil && tree.Outcome == nil && !tree.Removed && tree.Stage != "setup" {
		tree.Outcome = readAgentCallWorktreeOutcome(ctx, tree)
	}
	if tree := call.Worktree; tree != nil && tree.Outcome != nil && call.Result != nil {
		call.Result = new(*call.Result + "\n\n" + describeAgentCallWorktreeOutcome(tree))
	}
	return s.saveAgentCall(ctx, call)
}

func delegationRoots(c store.Conversation) []string {
	var roots []string
	_ = json.Unmarshal(c.ProjectPaths, &roots)
	if len(roots) == 0 {
		return []string{filepath.Clean(c.WorkspacePath)}
	}
	return roots
}
