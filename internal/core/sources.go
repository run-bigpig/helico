package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

func (s *Server) sourcesChanged() {
	s.sourceBroadcast.Lock()
	defer s.sourceBroadcast.Unlock()
	if result, err := s.sources.List(s.ctx); err == nil {
		s.broadcast("sources.listChanged", map[string]any{"sources": result})
	}
	if s.sourceUpdates != nil {
		s.sourceUpdates.ConnectionsChanged()
	}
}

func sourceLoginAnswer(raw json.RawMessage) any {
	var text *string
	if json.Unmarshal(raw, &text) == nil && text != nil && textLength(*text) <= 4000 {
		return *text
	}
	var choices []string
	if json.Unmarshal(raw, &choices) != nil || len(choices) == 0 {
		return nil
	}
	for _, choice := range choices {
		if choice == "" || textLength(choice) > 4000 {
			return nil
		}
	}
	return choices
}

func (s *Server) sourceCall(ctx context.Context, client *client, method string, params json.RawMessage) (any, error) {
	var input struct {
		sources.SettingsUpdate
		FlowID              string
		PromptID            string
		Value               json.RawMessage
		SupportsMultiSelect bool
		Key                 string
		Images              bool
		Options             sources.CommentOptions
		Agent               *string
		TaskID              string
	}
	switch method {
	case "sources.list", "sources.inbox":
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
	default:
		if _, err := object(params); err != nil || json.Unmarshal(params, &input) != nil {
			return nil, invalid("invalid source request")
		}
	}
	switch method {
	case "sources.saveSettings", "sources.login", "sources.disconnect", "sources.refresh", "sources.dismiss", "sources.restore",
		"sources.issue", "sources.issueComments", "sources.import":
		if !input.Ref.Valid() {
			return nil, invalid("invalid source instance")
		}
	}
	switch method {
	case "sources.issue", "sources.issueComments", "sources.import":
		input.Key = strings.TrimSpace(input.Key)
		if input.Key == "" || textLength(input.Key) > 160 {
			return nil, invalid("invalid issue key")
		}
	}
	switch method {
	case "sources.login", "sources.answer", "sources.cancelLogin":
		if _, err := uuid.Parse(input.FlowID); err != nil || len(input.FlowID) != 36 {
			return nil, invalid("invalid sign-in ID")
		}
	}
	var result any = map[string]bool{"ok": true}
	var err error
	switch method {
	case "sources.list":
		result, err = s.sources.List(ctx)
	case "sources.saveSettings":
		if input.Settings == nil || len(input.Settings) > 32 {
			return nil, invalid("invalid source settings")
		}
		for key, value := range input.Settings {
			if len(key) == 0 || textLength(key) > 32 || textLength(value) > 4000 {
				return nil, invalid("invalid source setting")
			}
		}
		result, err = s.sources.SaveSettings(ctx, input.SettingsUpdate)
	case "sources.login":
		err = s.sources.Login(ctx, client.login, input.Ref, input.FlowID, input.SupportsMultiSelect)
		result = map[string]string{"flowId": input.FlowID}
	case "sources.answer":
		value := sourceLoginAnswer(input.Value)
		if input.PromptID == "" || textLength(input.PromptID) > 64 || value == nil {
			return nil, invalid("invalid sign-in answer")
		}
		err = s.sources.Answer(client.login, input.FlowID, input.PromptID, value)
	case "sources.cancelLogin":
		err = s.sources.CancelLogin(client.login, input.FlowID)
	case "sources.disconnect":
		err = s.sources.Disconnect(input.Ref)
	case "sources.inbox":
		result, err = s.sources.Inboxes(ctx)
	case "sources.refresh":
		result, err = s.sources.Refresh(ctx, input.Ref)
	case "sources.dismiss", "sources.restore":
		if !protocol.IssueKey.MatchString(input.Key) {
			return nil, invalid("invalid issue key")
		}
		result, err = s.sources.SetDismissed(ctx, input.Ref, input.Key, method == "sources.dismiss")
	case "sources.issue":
		result, err = s.sources.Issue(ctx, input.Ref, input.Key, input.Images)
	case "sources.issueComments":
		if !input.Options.Valid() {
			return nil, invalid("invalid source comment options")
		}
		result, err = s.sources.IssueComments(ctx, input.Ref, input.Key, input.Options)
	case "sources.import":
		if input.Agent != nil && !slices.Contains(agentKinds, *input.Agent) {
			return nil, invalid("agent must name a supported agent")
		}
		result, err = s.sources.Import(ctx, input.Ref, input.Key, input.Agent)
	case "sources.resync":
		if input.TaskID == "" || len(input.TaskID) > 128 {
			return nil, invalid("invalid task ID")
		}
		result, err = s.sources.Resync(ctx, input.TaskID)
	}
	if err != nil {
		var rejection *protocol.RPCError
		if errors.As(err, &rejection) {
			return nil, rejection
		}
		var problem *plugin.Problem
		if errors.As(err, &problem) {
			return nil, protocol.Reject("source-"+problem.Code, problem.Message)
		}
		return nil, protocol.Reject("source-request-failed", err.Error())
	}
	if task, found := result.(protocol.Task); found {
		s.sourceUpdates.Initial(ctx, store.SourceTarget{Kind: "task", ID: task.ID})
		s.taskChanged(task)
	}
	return result, nil
}

func (s *Server) sourceUpdatesCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "sources.updates" {
		var issues taskParamIssues
		fields := issues.params(raw)
		if err := issues.err(); err != nil {
			return nil, err
		}
		var target store.SourceTarget
		if object := issues.object(fields["target"], []any{"target"}); object != nil {
			target.Kind = issues.enum(object["kind"], []any{"target", "kind"}, []string{"conversation", "task"})
			if id := issues.text(object["id"], []any{"target", "id"}, 1, 200, false); id != nil {
				target.ID = *id
			}
		}
		var before *int64
		if value := fields["before"]; value != nil {
			before = new(issues.boundedInteger(value, []any{"before"}, 0, 0, false))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.sourceUpdates.Page(ctx, target, before)
	}
	var input struct {
		Target    store.SourceTarget
		Watching  *bool
		Through   *int64
		RequestID string
	}
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &input) != nil {
		return nil, invalid("invalid source updates request")
	}
	if method == "sources.updateSummaries" {
		return s.sourceUpdates.Summaries(ctx)
	}
	if (input.Target.Kind != "task" && input.Target.Kind != "conversation") ||
		input.Target.ID == "" || textLength(input.Target.ID) > 200 {
		return nil, invalid("invalid source update target")
	}
	switch method {
	case "sources.refreshUpdates":
		return s.sourceUpdates.Refresh(ctx, input.Target)
	case "sources.setWatching":
		if input.Watching == nil {
			return nil, invalid("watching must be a boolean")
		}
		return s.sourceUpdates.Watching(ctx, input.Target, *input.Watching)
	case "sources.markUpdatesSeen":
		if input.Through == nil || *input.Through < 0 {
			return nil, invalid("through must be nonnegative")
		}
		return s.sourceUpdates.Seen(ctx, input.Target, *input.Through)
	case "sources.sendUpdates":
		if len(input.RequestID) != 36 || uuid.Validate(input.RequestID) != nil || input.Through == nil || *input.Through < 0 {
			return nil, invalid("requestId must be a UUID and through must be nonnegative")
		}
		return s.sourceUpdates.Send(ctx, input.Target, input.RequestID, *input.Through)
	}
	return nil, invalid("invalid source updates request")
}
