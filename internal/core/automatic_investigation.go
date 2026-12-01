package core

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"helico/internal/fileops"
	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

func (s *Server) automaticInvestigationCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "sources.autoInvestigations" {
		var issues taskParamIssues
		fields := issues.params(raw)
		if err := issues.err(); err != nil {
			return nil, err
		}
		ref := sources.Ref{
			Provider: issues.format(fields["provider"], []any{"provider"}, protocol.SourceID, "regex"),
			Instance: issues.format(fields["instance"], []any{"instance"}, protocol.SourceID, "regex"),
		}
		var cursor *string
		if value := fields["cursor"]; value != nil {
			cursor = issues.text(value, []any{"cursor"}, 0, 0, false)
		}
		limit := 30
		if value := fields["limit"]; value != nil {
			limit = int(issues.integer(value, []any{"limit"}, 1, 100))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.automatic.List(ctx, ref, cursor, limit)
	}
	var input struct {
		sources.Ref
		ID     string
		Config json.RawMessage
	}
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &input) != nil {
		return nil, invalid("invalid automatic investigation request")
	}
	switch method {
	case "sources.retryAutoInvestigation", "sources.cancelAutoInvestigation":
		if len(input.ID) != 36 || uuid.Validate(input.ID) != nil {
			return nil, invalid("investigation ID must be a UUID")
		}
		return s.automatic.ChangeRun(ctx, input.ID, method == "sources.retryAutoInvestigation")
	}
	if !input.Ref.Valid() {
		return nil, invalid("invalid source instance")
	}
	config := store.InvestigationConfig{ProjectPaths: []string{}, DailyLimit: 10}
	fields, err := object(input.Config)
	if err != nil || json.Unmarshal(input.Config, &config) != nil || config.ProjectPaths == nil ||
		len(config.ProjectPaths) > 10 || config.DailyLimit < 1 || config.DailyLimit > 100 {
		return nil, invalid("invalid automatic investigation configuration")
	}
	for _, name := range []string{"enabled", "dailyLimit", "note", "permissionMode", "model", "effort", "modelProvider"} {
		if string(fields[name]) == "null" {
			return nil, invalid(name + " cannot be null")
		}
	}
	config.Note = strings.TrimSpace(config.Note)
	if textLength(config.Note) > 100_000 {
		return nil, invalid("investigation note is too long")
	}
	for index, path := range config.ProjectPaths {
		config.ProjectPaths[index] = strings.TrimSpace(path)
		if config.ProjectPaths[index] == "" {
			return nil, invalid("investigation project path cannot be empty")
		}
	}
	for _, value := range []*string{config.Model, config.Effort} {
		if value != nil {
			*value = strings.TrimSpace(*value)
			if *value == "" || textLength(*value) > 200 {
				return nil, invalid("invalid model or effort")
			}
		}
	}
	if err := s.automatic.Save(ctx, input.Ref, config); err != nil {
		return nil, investigationFailure(err)
	}
	descriptors, err := s.sources.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range descriptors {
		if descriptor.Provider == input.Provider {
			s.broadcast("sources.listChanged", map[string]any{"sources": descriptors})
			return descriptor, nil
		}
	}
	return nil, protocol.Reject("source-unknown", "the source plugin is unavailable")
}

func (s *Server) validateAutomaticInvestigation(config store.InvestigationConfig) error {
	if config.Agent == nil || *config.Agent != "codex" {
		return protocol.Reject("agent-unavailable", "the selected agent is unavailable")
	}
	if config.ModelProvider != nil {
		return protocol.Reject("model-provider-unavailable", "custom model providers are unavailable")
	}
	if config.PermissionMode != nil {
		if _, supported := codexModes[*config.PermissionMode]; !supported || *config.PermissionMode == "bypass" {
			return protocol.Reject("chat-option-invalid", "invalid investigation permission mode")
		}
	}
	for _, project := range config.ProjectPaths {
		path, err := normalizeRepoPath(project, s.home)
		if err != nil || !fileops.IsDirectory(path) {
			return protocol.Reject("missing-repo", "项目不存在："+project)
		}
	}
	return nil
}

func (s *Server) launchAutomaticInvestigation(ctx context.Context, run store.InvestigationRun) error {
	if run.Config == nil {
		return protocol.Reject("invalid-configuration", "自动排查需要配置")
	}
	if err := s.automatic.Guard(ctx, run.ID, run.Key); err != nil {
		return err
	}
	if current, err := s.db.Conversation(ctx, run.ID); err == nil {
		if current.AutoInvestigationID == nil {
			return protocol.Reject("invalid-configuration", "排查会话标识已被占用")
		}
		_, err = s.retryInvestigation(ctx, run.ID, true)
		return err
	}
	ref := sources.Ref{Provider: run.Provider, Instance: run.Instance}
	related, err := s.db.SourceIssueRelations(ctx, ref.Provider, ref.Instance)
	if err != nil {
		return err
	}
	if related.Conversations[run.Key] != "" || related.Imported[run.Key] || related.Dismissed[run.Key] {
		return protocol.Reject("source-already-investigated", "问题已有任务或排查会话")
	}
	issue, err := s.sources.Investigation(ctx, ref, run.Key)
	if err != nil {
		return investigationFailure(err)
	}
	if err := s.automatic.Guard(issue.Context(), run.ID, issue.Source.Key); err != nil {
		return err
	}
	mode := "readOnly"
	if run.Config.PermissionMode != nil {
		mode = *run.Config.PermissionMode
	}
	fields := map[string]json.RawMessage{
		"projectPaths": encodeJSON(run.Config.ProjectPaths), "agent": encodeJSON(run.Config.Agent),
		"deferStart": json.RawMessage("true"), "permissionMode": encodeJSON(mode),
	}
	if run.Config.Model != nil {
		fields["model"] = encodeJSON(*run.Config.Model)
	}
	if run.Config.Effort != nil {
		fields["effort"] = encodeJSON(*run.Config.Effort)
	}
	_, err = s.openInvestigation(ctx, issue, fields, investigationOptions{Note: run.Config.Note, Images: []string{}, Automatic: true}, run.ID)
	return err
}

func (s *Server) observeAutomaticInvestigation(ctx context.Context, run store.InvestigationRun) sources.AutomaticObservation {
	conversation, err := s.db.Conversation(ctx, run.ID)
	if err != nil {
		return sources.AutomaticObservation{}
	}
	if conversation.SessionID != nil && conversation.Agent == "codex" {
		_, _ = s.readyDaemon(ctx)
		if latest, err := s.db.Conversation(ctx, run.ID); err == nil {
			conversation = latest
		}
	}
	view := s.conversationView(conversation)
	state, _ := s.sourceDeliveryReceipt(ctx, investigationReceipt(conversation.ID, true))
	observation := sources.AutomaticObservation{Found: true, CreatedAt: view.CreatedAt, Active: view.SessionID != nil, Receipt: state,
		Preparing: view.Preparing != nil || view.Starting}
	if view.Preparing != nil && view.Preparing.Error != nil {
		observation.Problem = protocol.Reject(view.Preparing.Reason, *view.Preparing.Error)
	}
	if view.Chat != nil {
		observation.Idle = view.Chat.Turn == "idle"
		observation.Awaiting = view.Chat.Turn == "awaiting" || view.Chat.Request != nil
	}
	if run.ImagesPending && observation.Active && !observation.Preparing && !observation.Awaiting &&
		(state == "submitted" || run.Submitted) {
		s.resumeAutomaticInvestigationImages(ctx, run)
	}
	return observation
}

func (s *Server) resumeAutomaticInvestigationImages(ctx context.Context, run store.InvestigationRun) {
	if _, active := s.investigationImages.Load(run.ID); active || !s.automatic.RecoverImages(ctx, run) {
		return
	}
	if _, active := s.investigationImages.LoadOrStore(run.ID, struct{}{}); active {
		return
	}
	go func() {
		defer func() {
			if s.ctx.Err() == nil {
				s.automatic.ImagesPending(run.ID, false)
			}
			s.investigationImages.Delete(run.ID)
		}()
		ref := sources.Ref{Provider: run.Provider, Instance: run.Instance}
		issue, err := s.sources.Investigation(s.ctx, ref, run.Key)
		if err != nil || s.automatic.Guard(issue.Context(), run.ID, issue.Source.Key) != nil {
			return
		}
		preview, err := s.sources.FetchInvestigation(issue.Context(), issue, true)
		s.sendLateInvestigationImages(issue.Context(), run.ID, issue.Source, investigationResult{preview, err}, true)
	}()
}
