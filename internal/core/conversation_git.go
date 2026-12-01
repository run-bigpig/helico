package core

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

func (s *Server) conversationGitCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "conversations.branches" || method == "conversations.branchOptions" {
		input, err := parseConversationQuery(raw, false)
		if err != nil {
			return nil, err
		}
		return s.conversationBranches(ctx, method, input.ID)
	}
	var input struct{ ID, Project, Ref, Name, Message string }
	if json.Unmarshal(raw, &input) != nil || uuid.Validate(input.ID) != nil || len(input.ID) != 36 {
		return nil, invalid("id must be a UUID")
	}
	if input.Project == "" {
		return nil, invalid("expected a project")
	}
	target := gitTarget{Kind: "conversation", ID: input.ID, Project: input.Project}
	var action gitAction
	switch method {
	case "conversations.switchBranch":
		if input.Ref == "" || textLength(input.Ref) > 500 {
			return nil, invalid("expected a branch reference")
		}
		action = gitAction{Kind: "switch", Ref: input.Ref}
	case "conversations.createBranch":
		input.Name = strings.TrimSpace(input.Name)
		if input.Name == "" || textLength(input.Name) > 200 {
			return nil, invalid("expected a branch name")
		}
		checkout := true
		action = gitAction{Kind: "create", Ref: "HEAD", Name: input.Name, Checkout: &checkout}
	case "conversations.commit", "conversations.commitPush":
		input.Message = strings.TrimSpace(input.Message)
		if input.Message == "" || textLength(input.Message) > 10000 {
			return nil, invalid("expected a commit message")
		}
		push := method == "conversations.commitPush"
		action = gitAction{Kind: "commit", Message: input.Message, Push: &push}
	case "conversations.push":
		action = gitAction{Kind: "push"}
	default:
		return nil, invalid("unknown conversation Git method")
	}

	result, err := s.executeGit(ctx, target, action)
	if err != nil {
		return nil, err
	}
	if action.Kind == "switch" || action.Kind == "create" {
		conversation, err := s.db.Conversation(ctx, input.ID)
		return s.conversationView(conversation), err
	}
	reply := map[string]string{"branch": result.Branch}
	if action.Kind == "commit" {
		reply["commit"] = result.Commit
	}
	if action.Kind == "push" || isTrue(action.Push) {
		reply["upstream"] = result.Upstream
	}
	return reply, nil
}

func (s *Server) conversationBranches(ctx context.Context, method, id string) (any, error) {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := json.Unmarshal(conversation.ProjectPaths, &paths); err != nil {
		return nil, err
	}
	if method == "conversations.branches" {
		heads := make([]projectHead, 0, len(paths))
		for _, path := range paths {
			head := projectHead{Path: path}
			readProjectHead(ctx, path, &head)
			heads = append(heads, head)
		}
		return heads, ctx.Err()
	}
	options := make([]any, 0, len(paths))
	for _, path := range paths {
		branchOptions, err := s.readProjectBranchOptions(ctx, path, id)
		if err != nil {
			return nil, err
		}
		options = append(options, branchOptions)
	}
	return options, ctx.Err()
}
