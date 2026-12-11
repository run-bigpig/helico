package core

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"helico/internal/agents/accounts"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) setAgentDefaultModel(ctx context.Context, raw json.RawMessage) (accounts.View, error) {
	var input struct {
		Agent   string
		Binding *accounts.ModelBinding
	}
	fields, err := object(raw)
	if err != nil || len(fields["binding"]) == 0 || json.Unmarshal(raw, &input) != nil || !supportedChatAgent(input.Agent) {
		return accounts.View{}, invalid("invalid agent model binding")
	}
	if input.Binding != nil {
		if err := s.validateModelBinding(ctx, input.Agent, *input.Binding, nil); err != nil {
			return accounts.View{}, err
		}
	}
	s.accounts.mu.Lock()
	defer s.accounts.mu.Unlock()
	next := *s.loadAccountsLocked()
	next.DefaultModels = maps.Clone(next.DefaultModels)
	if input.Binding == nil {
		delete(next.DefaultModels, input.Agent)
	} else {
		if next.DefaultModels == nil {
			next.DefaultModels = make(map[string]accounts.ModelBinding)
		}
		next.DefaultModels[input.Agent] = *input.Binding
	}
	if err := s.saveAccountsLocked(next); err != nil {
		return accounts.View{}, err
	}
	return s.publishAccountsLocked(), nil
}

func (s *Server) validateModelBinding(ctx context.Context, agent string, binding accounts.ModelBinding, account *string) error {
	if binding.Model == "" || textLength(binding.Model) > 200 || binding.Effort != nil && (*binding.Effort == "" || textLength(*binding.Effort) > 200) {
		return invalid("invalid model or effort")
	}
	if binding.ModelProvider != nil {
		provider, _, err := s.modelProviderForStage(ctx, binding.ModelProvider, "", agent, true)
		if err != nil {
			return err
		}
		return provider.validateOptions(agent, &binding.Model, binding.Effort)
	}
	params := map[string]string{"agent": agent}
	if account != nil {
		params["account"] = *account
	}
	catalog, err := s.chatCatalogCall(ctx, encodeJSON(params))
	if err != nil {
		return err
	}
	if catalog != nil {
		for _, model := range catalog.Models {
			if model.ID == binding.Model && (binding.Effort == nil || slices.Contains(model.Efforts, *binding.Effort)) {
				return nil
			}
		}
	}
	return protocol.Reject("chat-option-invalid", "这个 Agent 当前未提供所选模型或推理强度")
}

func (s *Server) resolveDefaultModel(agent string, options taskChatOptions) taskChatOptions {
	if options.ModelProvider != nil || options.Model != nil || options.Account != nil {
		return options
	}
	s.accounts.mu.Lock()
	binding, found := s.loadAccountsLocked().DefaultModels[agent]
	s.accounts.mu.Unlock()
	if found {
		options.ModelProvider, options.Model = binding.ModelProvider, &binding.Model
		if options.Effort == nil {
			options.Effort = binding.Effort
		}
		options.inheritedModel = true
	}
	return options
}

func conversationModelOptions(conversation store.Conversation) taskChatOptions {
	return taskChatOptions{ModelProvider: conversation.ModelProvider, Model: conversation.ChatOptions.Model,
		Effort: conversation.ChatOptions.Effort, Account: conversation.ChatOptions.Account}
}

func (s *Server) modelOptionsForConversation(conversation store.Conversation) taskChatOptions {
	options := conversationModelOptions(conversation)
	if conversation.HelperOf == nil && string(conversation.Channel) == "null" {
		options = s.resolveDefaultModel(conversation.Agent, options)
	}
	return options
}

func (s *Server) providerForConversation(ctx context.Context, conversation store.Conversation) (*modelProviderLaunch, *store.ConversationRoute, error) {
	options := s.modelOptionsForConversation(conversation)
	id := conversation.ID
	if options.inheritedModel {
		id = ""
	}
	return s.modelProviderForStage(ctx, options.ModelProvider, id, conversation.Agent, options.inheritedModel)
}

func (s *Server) refreshLiveDefaultModel(ctx context.Context, conn *daemon.Client, conversation store.Conversation, stage *chatSession) (store.Conversation, bool, error) {
	selected := conversationModelOptions(conversation)
	if selected.ModelProvider != nil || selected.Account != nil ||
		conversation.HelperOf != nil || string(conversation.Channel) != "null" {
		return conversation, false, nil
	}
	desired := s.resolveDefaultModel(conversation.Agent, selected)
	provider, _, err := s.modelProviderForStage(ctx, desired.ModelProvider, "", conversation.Agent, true)
	if err != nil {
		return conversation, false, err
	}
	if provider != nil {
		if err := provider.validateOptions(conversation.Agent, desired.Model, desired.Effort); err != nil {
			return conversation, false, err
		}
	}
	account := s.effectiveAccount(conversation.Agent, nil)
	stage.mu.Lock()
	sameAccount := provider != nil || stage.account == "" || stageAccount(stage) == account
	if sameAccount && !desired.inheritedModel && stage.chat.defaultModel == nil && !stage.usesModelProvider {
		stage.mu.Unlock()
		return conversation, false, nil
	}
	same := sameAccount && sameModelProviderRoute(stage.providerRoute, provider)
	if stage.chat.defaultModel != nil {
		same = same && desired.Model != nil && stage.chat.defaultModel.Model == *desired.Model && sameText(stage.chat.defaultModel.Effort, desired.Effort)
	} else if desired.Model != nil {
		same = same && stage.chat.model == *desired.Model && (desired.Effort == nil || stage.chat.effort == *desired.Effort)
	}
	stage.mu.Unlock()
	if same {
		return conversation, false, nil
	}
	stopped, err := s.stopChatWithPolicy(ctx, conn, stage, stopIdleChat)
	return stopped, err == nil, err
}
