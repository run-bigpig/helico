package sources

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/plugins"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

type LoginOwner struct {
	Notify func(method string, params any)
}

type pendingPrompt struct {
	id       string
	multiple bool
	answer   chan any
	answered bool
}

type loginFlow struct {
	ref                 Ref
	id                  string
	owner               *LoginOwner
	ctx                 context.Context
	cancel              context.CancelCauseFunc
	supportsMultiSelect bool
	prompts             sync.Mutex
	pending             *pendingPrompt
}

func (s *Service) Login(ctx context.Context, owner *LoginOwner, ref Ref, id string, supportsMultiSelect bool) error {
	provider, err := s.provider(ref.Provider)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flows[id] != nil {
		return &plugin.Problem{Code: "login-duplicate", Message: "that sign-in ID is taken"}
	}
	for _, flow := range s.flows {
		if flow.ref == ref {
			return &plugin.Problem{Code: "login-in-progress", Message: "a sign-in for this source is already in progress"}
		}
	}
	config, err := readConfig(s.home)
	if err != nil {
		return err
	}
	instance, found := configured(config, provider, ref)
	if !found {
		return &plugin.Problem{Code: "not-configured", Message: "save the settings before signing in"}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	flow := &loginFlow{ref: ref, id: id, owner: owner, ctx: ctx, cancel: cancel, supportsMultiSelect: supportsMultiSelect}
	s.flows[id] = flow
	stop := context.AfterFunc(s.ctx, func() { cancel(context.Cause(s.ctx)) })
	if !s.background.start(s.ctx, func() {
		defer stop()
		s.runLogin(flow, provider, instance.Settings)
	}) {
		stop()
		cancel(context.Cause(s.ctx))
		delete(s.flows, id)
		return s.ctx.Err()
	}
	return nil
}

func (s *Service) Answer(owner *LoginOwner, id, promptID string, value any) error {
	flow, err := s.ownedFlow(owner, id)
	if err != nil {
		return err
	}
	flow.prompts.Lock()
	defer flow.prompts.Unlock()
	if flow.pending == nil || flow.pending.id != promptID || flow.pending.answered || flow.ctx.Err() != nil {
		return &plugin.Problem{Code: "login-stale", Message: "that question is no longer open"}
	}
	if _, multiple := value.([]string); multiple != flow.pending.multiple {
		return &plugin.Problem{Code: "invalid-settings", Message: "the answer does not match the sign-in prompt"}
	}
	flow.pending.answered = true
	flow.pending.answer <- value
	return nil
}

func (s *Service) CancelLogin(owner *LoginOwner, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	flow := s.flows[id]
	if flow == nil || flow.owner != owner {
		return &plugin.Problem{Code: "login-not-found", Message: "no such sign-in in progress"}
	}
	flow.cancel(&plugin.Problem{Code: "login-cancelled", Message: "sign-in cancelled"})
	return nil
}

func (s *Service) ownedFlow(owner *LoginOwner, id string) (*loginFlow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	flow := s.flows[id]
	if flow == nil || flow.owner != owner {
		return nil, &plugin.Problem{Code: "login-not-found", Message: "no such sign-in in progress"}
	}
	return flow, nil
}

// The caller holds mu while changing the instance's persisted settings or credential.
func (s *Service) reset(ref Ref) {
	if state := s.inboxes[ref]; state != nil {
		state.cancel()
		delete(s.inboxes, ref)
	}
	for _, flow := range s.flows {
		if flow.ref == ref {
			flow.cancel(&plugin.Problem{Code: "login-cancelled", Message: "source changed"})
		}
	}
	if s.automatic != nil {
		s.automatic.Reset(ref)
	}
}

func (s *Service) runLogin(flow *loginFlow, provider plugins.Source, settings map[string]string) {
	defer flow.cancel(nil)
	raw, err := s.registry.SourceCall(flow.ctx, provider, pluginv1.Operation_OPERATION_LOGIN, map[string]any{
		"source": provider.ID, "settings": settings, "supportsMultiSelect": flow.supportsMultiSelect,
	}, flow)
	var result struct {
		Credential store.Credential
		Account    string
	}
	if err == nil && (json.Unmarshal(raw, &result) != nil || len([]rune(result.Account)) > 200) {
		err = errors.New("invalid account returned by source")
	}

	s.mu.Lock()
	if cause := context.Cause(flow.ctx); cause != nil {
		err = cause
	}
	if err == nil {
		current, findErr := s.provider(provider.ID)
		if findErr != nil || current.PluginID != provider.PluginID || current.Version != provider.Version {
			err = &plugin.Problem{Code: "login-cancelled", Message: "source changed"}
		} else {
			record := &store.CredentialRecord{Credential: result.Credential, Account: &result.Account, UpdatedAt: time.Now().UnixMilli()}
			err = s.credentials.Set(flow.ref.Provider, flow.ref.Instance, record)
		}
	}
	delete(s.flows, flow.id)
	var account *string
	var problem *plugin.Problem
	if err == nil {
		s.reset(flow.ref)
		account = &result.Account
	} else if !errors.As(err, &problem) {
		problem = &plugin.Problem{Code: "request-failed", Message: err.Error()}
		if errors.Is(err, context.Canceled) {
			problem = &plugin.Problem{Code: "login-cancelled", Message: "sign-in cancelled"}
		}
	}
	s.mu.Unlock()
	if err == nil {
		s.changed()
		s.NotifyInbox(flow.ref)
		s.queueInboxRefresh(flow.ref)
	}
	flow.owner.Notify("sources.loginFinished", map[string]any{
		"flowId": flow.id, "provider": flow.ref.Provider, "instance": flow.ref.Instance, "account": account, "problem": problem,
	})
}

func (flow *loginFlow) Notify(ctx context.Context, body json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var message struct{ Message string }
	if json.Unmarshal(body, &message) != nil || message.Message == "" {
		return errors.New("invalid source sign-in notice")
	}
	flow.owner.Notify("sources.loginNotice", map[string]any{"flowId": flow.id, "notice": body})
	return nil
}

func (flow *loginFlow) Prompt(ctx context.Context, body json.RawMessage) (json.RawMessage, error) {
	var prompt struct{ Kind, Label string }
	if json.Unmarshal(body, &prompt) != nil || prompt.Label == "" {
		return nil, errors.New("invalid source sign-in prompt")
	}
	switch prompt.Kind {
	case "text", "secret", "select":
	case "multi-select":
		if !flow.supportsMultiSelect {
			return nil, errors.New("the sign-in client does not support multiple choices")
		}
	default:
		return nil, errors.New("invalid source sign-in prompt")
	}
	flow.prompts.Lock()
	if flow.pending != nil || ctx.Err() != nil {
		flow.prompts.Unlock()
		return nil, errors.New("another sign-in prompt is in progress or the flow was cancelled")
	}
	waiter := &pendingPrompt{id: uuid.NewString(), multiple: prompt.Kind == "multi-select", answer: make(chan any, 1)}
	flow.pending = waiter
	flow.prompts.Unlock()
	defer func() {
		flow.prompts.Lock()
		flow.pending = nil
		flow.prompts.Unlock()
	}()
	flow.owner.Notify("sources.loginPrompt", map[string]any{"flowId": flow.id, "promptId": waiter.id, "prompt": body})
	timer := time.NewTimer(5 * time.Minute)
	defer timer.Stop()
	select {
	case input := <-waiter.answer:
		return json.Marshal(input)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		problem := &plugin.Problem{Code: "login-timeout", Message: "no answer in time"}
		flow.cancel(problem)
		return nil, problem
	}
}

func (*loginFlow) Browser(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("plugin browser sessions are unavailable")
}
