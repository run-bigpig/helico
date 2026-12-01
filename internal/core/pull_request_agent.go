package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

const pullRequestAgentTool = "helico_pull_request_create"
const pullRequestApprovalWait = 20 * time.Second

func pullRequestApprovalItem(id string, ask chatAsk) chatItem {
	return chatItem{"kind": "approval", "requestId": id, "tool": pullRequestAgentTool, "title": ask.Title,
		"detail": ask.Detail, "toolItemId": nil, "resolution": nil, "decisions": []string{"allow", "allowForSession", "deny"}}
}

type pullRequestDecision struct {
	id         string
	answered   chan struct{}
	resolution string
}

type agentPullRequestRun struct {
	Outcome string           `json:"outcome"`
	Link    *pullRequestLink `json:"link,omitempty"`
}

func (s *Server) checkPullRequestToolScope(ctx context.Context, id, method string, raw json.RawMessage) error {
	refused := protocol.Reject("pull-request-tool-scope", "the request is outside the conversation scope")
	var input struct{ ConversationID, TaskID string }
	if json.Unmarshal(raw, &input) != nil {
		return refused
	}
	switch method {
	case "pullRequests.agentCreate":
		if id == input.ConversationID {
			return nil
		}
	case "pullRequests.list", "pullRequests.refresh":
		conversation, err := s.db.Conversation(ctx, id)
		if err != nil {
			return err
		}
		if conversation.TaskID != nil && *conversation.TaskID == input.TaskID {
			return nil
		}
	}
	return refused
}

func (s *Server) agentCreatePullRequest(ctx context.Context, client *client, raw json.RawMessage) (agentPullRequestRun, error) {
	var request struct {
		pullRequestCreateFields
		ConversationID, RepoPath string
	}
	if json.Unmarshal(raw, &request) != nil {
		return agentPullRequestRun{}, invalid("invalid pull request fields")
	}
	if client == nil || client.pullRequestToolID.Load() == nil || *client.pullRequestToolID.Load() != request.ConversationID {
		return agentPullRequestRun{}, protocol.Reject("pull-request-tool-scope", "agent pull requests require a scoped connection")
	}
	request.Title, request.Base, request.RepoPath = strings.TrimSpace(request.Title), strings.TrimSpace(request.Base), strings.TrimSpace(request.RepoPath)
	if request.Title == "" || textLength(request.Title) > 256 || textLength(request.Base) > 500 ||
		textLength(request.Body) > 65536 || request.Draft == nil {
		return agentPullRequestRun{}, invalid("invalid pull request fields")
	}
	conversation, err := s.db.Conversation(ctx, request.ConversationID)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	if conversation.TaskID == nil {
		return agentPullRequestRun{}, protocol.Reject("pull-request-not-task", "这条会话不是任务，没有可开 PR 的分支。")
	}
	if conversation.WorkspaceReadOnly || conversation.PlanOnly {
		return agentPullRequestRun{}, protocol.Reject("read-only-workspace", "只读的会话不能开 PR。")
	}
	task, err := s.db.Task(ctx, *conversation.TaskID)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	stage, err := s.pullRequestTurn(conversation, task)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	project, err := pullRequestTaskRepo(task, request.RepoPath)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	eligible, err := s.checkPullRequest(ctx, task.ID, project, request.Base)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	if eligible.Blocker != nil && *eligible.Blocker != "base-missing" {
		if *eligible.Blocker == "existing-pr" && eligible.Existing != nil {
			return agentPullRequestRun{Outcome: "created", Link: eligible.Existing}, nil
		}
		reason := "pull-request-" + *eligible.Blocker
		return agentPullRequestRun{}, protocol.Reject(reason, reason)
	}
	base := eligible.Base
	if request.Base == "" && eligible.BaseFallback != nil {
		base = eligible.BaseFallback
	}
	if base == nil || eligible.HeadBranch == nil {
		return agentPullRequestRun{}, protocol.Reject("pull-request-not-github", "pull-request-not-github")
	}
	request.Base, request.From = *base, *eligible.HeadBranch
	switch conversation.Agent {
	case "claude", "cursor", "zcode":
		// The agent asks the user for permission to call the MCP tool.
	default:
		key := sha256.Sum256(encodeJSON(struct {
			Path   string
			Fields pullRequestCreateFields
		}{project.Path, request.pullRequestCreateFields}))
		ask := chatAsk{Kind: "pull-request", Title: request.Title, Detail: request.From + " → " + request.Base}
		outcome, err := s.approveAgentPullRequest(ctx, stage, key, ask)
		if err != nil || outcome != "allowed" {
			return agentPullRequestRun{Outcome: outcome}, err
		}
	}
	current, err := s.db.Conversation(ctx, conversation.ID)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	if current.SessionID == nil || *current.SessionID != stage.sessionID || current.WorkspaceReadOnly || current.PlanOnly {
		return agentPullRequestRun{}, protocol.Reject("chat-not-running", "the conversation has changed")
	}
	task, err = s.db.Task(ctx, task.ID)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	if _, err := s.pullRequestTurn(current, task); err != nil {
		return agentPullRequestRun{}, err
	}
	project, err = pullRequestTaskRepo(task, project.Path)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	link, err := s.openPullRequest(ctx, task, project, request.pullRequestCreateFields, current.ID)
	if err != nil {
		return agentPullRequestRun{}, err
	}
	return agentPullRequestRun{Outcome: "created", Link: &link}, nil
}

func (s *Server) pullRequestTurn(conversation store.Conversation, task protocol.Task) (*chatSession, error) {
	if task.Status == protocol.Running && task.ConversationID != nil && *task.ConversationID == conversation.ID &&
		conversation.SessionID != nil && conversation.ArchivedAt == nil {
		if value, found := s.chatSessions.Load(*conversation.SessionID); found {
			stage := value.(*chatSession)
			stage.mu.Lock()
			active := !stage.exited && !stage.stopping && !stage.starting
			readOnly := stage.chat.permission == "plan" || stage.chat.permission == "readOnly"
			stage.mu.Unlock()
			if active && stage.conversationID == conversation.ID {
				if readOnly {
					return nil, protocol.Reject("read-only-workspace", "只读的会话不能开 PR。")
				}
				return stage, nil
			}
		}
	}
	return nil, protocol.Reject("chat-not-running", "the task conversation is not running")
}

func (s *Server) approveAgentPullRequest(ctx context.Context, stage *chatSession, key [32]byte, ask chatAsk) (string, error) {
	stage.mu.Lock()
	decision := stage.pullRequestApprovals[key]
	if decision == nil {
		decision = &pullRequestDecision{id: uuid.NewString(), answered: make(chan struct{})}
		records := []chatRecord{{Dir: "ask", At: time.Now().UnixMilli(), RequestID: decision.id, Ask: &ask}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			stage.mu.Unlock()
			return "", err
		}
		if stage.pullRequestApprovals == nil {
			stage.pullRequestApprovals = make(map[[32]byte]*pullRequestDecision)
		}
		stage.pullRequestApprovals[key] = decision
		if err := s.applyChatRecords(s.ctx, stage, records); err != nil {
			delete(stage.pullRequestApprovals, key)
			stage.mu.Unlock()
			return "", err
		}
		go s.broadcastConversation(s.ctx, stage.conversationID)
	}
	stage.mu.Unlock()
	timer := time.NewTimer(pullRequestApprovalWait)
	defer timer.Stop()
	select {
	case <-decision.answered:
		stage.mu.Lock()
		defer stage.mu.Unlock()
		if stage.pullRequestApprovals[key] != decision {
			return "denied", nil
		}
		delete(stage.pullRequestApprovals, key)
		return decision.resolution, nil
	case <-stage.done:
		return "denied", nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "awaiting", nil
	}
}

// The conversation's stage is locked by the response handler.
func (s *Server) answerPullRequest(ctx context.Context, stage *chatSession, input conversationInput) error {
	var resolution string
	switch input.Decision {
	case "allow":
		resolution = "allowed"
	case "allowForSession":
		resolution = "allowedForSession"
	case "deny":
		resolution = "denied"
	}
	if input.Choice != "" || resolution == "" {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	for _, decision := range stage.pullRequestApprovals {
		if decision.id != input.RequestID || decision.resolution != "" {
			continue
		}
		records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: input.RequestID, Resolution: resolution}}
		if err := appendChatRecords(stage.logPath, records); err != nil {
			return err
		}
		decision.resolution = resolution
		if resolution == "allowedForSession" {
			decision.resolution = "allowed"
		}
		close(decision.answered)
		return s.applyChatRecords(ctx, stage, records)
	}
	return protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
}
