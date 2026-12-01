package core

import (
	"context"
	"encoding/json"

	"helico/internal/store"
)

type conversationConfiguration struct {
	Agent          string          `json:"agent"`
	ProjectPaths   json.RawMessage `json:"projectPaths"`
	ModelProvider  *string         `json:"modelProvider"`
	PermissionMode *string         `json:"permissionMode"`
	Model          *string         `json:"model"`
	Effort         *string         `json:"effort"`
}

func (s *Server) conversationConfiguration(ctx context.Context, conversation store.Conversation) (conversationConfiguration, error) {
	if conversation.TaskID != nil || conversation.DiscussionID != nil || conversation.SquadRunID != nil ||
		conversation.RoutineID != nil || conversation.ParentConversationID != nil || conversation.HelperOf != nil || string(conversation.Channel) != "null" {
		return conversationConfiguration{}, invalid("只能沿用普通会话的配置")
	}
	result := conversationConfiguration{Agent: conversation.Agent, ProjectPaths: conversation.ProjectPaths, ModelProvider: conversation.ModelProvider}
	stages, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return result, err
	}
	var state chatItem
	if len(stages) != 0 && stages[len(stages)-1].Agent == conversation.Agent {
		items, err := s.stageChatItems(ctx, stages[len(stages)-1])
		if err != nil {
			return result, err
		}
		for i := len(items) - 1; i >= 0; i-- {
			if items[i]["kind"] == "state" {
				state = items[i]
				break
			}
		}
	}
	result.PermissionMode = chatStateText(state["permissionMode"])
	result.Model = chatStateText(state["model"])
	result.Effort = chatStateText(state["effort"])
	if conversation.SessionID == nil || state == nil {
		choice := conversation.ChatOptions
		if choice.PermissionMode != nil {
			result.PermissionMode = choice.PermissionMode
		}
		if choice.Model != nil {
			if result.Model == nil || *choice.Model != *result.Model {
				result.Effort = nil
			}
			result.Model = choice.Model
		}
		if choice.Effort != nil {
			result.Effort = choice.Effort
		}
	}
	return result, nil
}

func chatStateText(value any) *string {
	switch text := value.(type) {
	case string:
		return optionalText(text)
	case *string:
		return text
	default:
		return nil
	}
}
