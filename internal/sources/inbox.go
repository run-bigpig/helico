package sources

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"helico/internal/plugins"
	"helico/internal/protocol"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

const inboxRefreshTimeout = time.Minute

type Inbox struct {
	Ref
	Active            bool                     `json:"active"`
	Items             []protocol.SourceIssue   `json:"items"`
	Projects          []protocol.SourceProject `json:"projects,omitempty"`
	Dismissed         []protocol.SourceIssue   `json:"dismissed"`
	RefreshedAt       *int64                   `json:"refreshedAt"`
	Refreshing        bool                     `json:"refreshing"`
	Problem           *plugin.Problem          `json:"problem"`
	AutoInvestigation *AutoInvestigationInfo   `json:"autoInvestigation,omitempty"`
}

type inboxState struct {
	ctx         context.Context
	cancel      context.CancelFunc
	pluginID    string
	version     string
	found       []protocol.SourceIssue
	projects    []protocol.SourceProject
	refreshedAt *int64
	lastRefresh time.Time
	problem     *plugin.Problem
	done        chan struct{}
}

// Poll refreshes configured inboxes and waits for background work after cancellation.
func (s *Service) Poll() {
	defer s.background.wait()
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		list, err := s.List(s.ctx)
		if err == nil {
			for _, descriptor := range list {
				for _, instance := range descriptor.Instances {
					if instance.ready {
						s.queueInboxRefresh(Ref{descriptor.Provider, instance.Instance})
					}
				}
			}
		}
		select {
		case <-ticker.C:
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Service) Inboxes(ctx context.Context) ([]Inbox, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	result := []Inbox{}
	for _, descriptor := range list {
		for _, instance := range descriptor.Instances {
			inbox, err := s.inboxSnapshot(ctx, Ref{descriptor.Provider, instance.Instance}, instance.ready)
			if err != nil {
				return nil, err
			}
			result = append(result, inbox)
		}
	}
	return result, nil
}

func (s *Service) inboxSnapshot(ctx context.Context, ref Ref, active bool) (Inbox, error) {
	s.mu.Lock()
	inbox := Inbox{Ref: ref, Active: active, Items: []protocol.SourceIssue{}, Dismissed: []protocol.SourceIssue{}}
	var found []protocol.SourceIssue
	if state := s.inboxes[ref]; state != nil {
		inbox.RefreshedAt, inbox.Refreshing, inbox.Problem = state.refreshedAt, state.done != nil, state.problem
		found, inbox.Projects = state.found, state.projects
	}
	s.mu.Unlock()
	if s.automatic != nil {
		info := s.automatic.Info(ctx, ref)
		inbox.AutoInvestigation = &info
	}
	if len(found) == 0 {
		return inbox, nil
	}
	relations, err := s.db.SourceIssueRelations(ctx, ref.Provider, ref.Instance)
	if err != nil {
		return Inbox{}, err
	}
	for _, issue := range found {
		if relations.Imported[issue.Key] {
			continue
		}
		if id := relations.Conversations[issue.Key]; id != "" {
			issue.ConversationID = &id
		}
		if s.automatic != nil && inbox.AutoInvestigation.Config.Enabled {
			issue.AutoInvestigation = s.automatic.Issue(ctx, ref, issue.Key)
		}
		if relations.Dismissed[issue.Key] {
			inbox.Dismissed = append(inbox.Dismissed, issue)
		} else {
			inbox.Items = append(inbox.Items, issue)
		}
	}
	return inbox, nil
}

func (s *Service) inbox(ctx context.Context, ref Ref) (Inbox, error) {
	_, _, credential, _, _, err := s.ready(ctx, ref, true)
	if err != nil {
		return Inbox{}, err
	}
	return s.inboxSnapshot(ctx, ref, credential != nil)
}

func (s *Service) NotifyInbox(ref Ref) {
	if _, _, credential, _, state, err := s.ready(s.ctx, ref, true); err == nil {
		s.publishInbox(ref, state, credential != nil)
	}
}

func (s *Service) publishInbox(ref Ref, state *inboxState, active bool) {
	inbox, err := s.inboxSnapshot(state.ctx, ref, active)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A settings change can replace this state's snapshot while a refresh is finishing.
	if s.inboxes[ref] == state && state.ctx.Err() == nil {
		s.inboxChanged(inbox)
	}
}

func (s *Service) queueInboxRefresh(ref Ref) {
	s.background.start(s.ctx, func() { s.refreshSaved(ref) })
}

func (s *Service) refreshSaved(ref Ref) {
	_, _ = s.Refresh(s.ctx, ref)
}

func (s *Service) ready(ctx context.Context, ref Ref, requireInbox bool) (plugins.Source, instanceConfig, *store.Credential, credentialStatus, *inboxState, error) {
	provider, err := s.provider(ref.Provider)
	if err != nil {
		return provider, instanceConfig{}, nil, credentialStatus{}, nil, err
	}
	s.mu.Lock()
	current := s.inboxes[ref]
	if current != nil && (current.pluginID != provider.PluginID || current.version != provider.Version) {
		s.reset(ref)
		current = nil
	}
	if current == nil {
		stateCtx, cancel := context.WithCancel(s.ctx)
		current = &inboxState{ctx: stateCtx, cancel: cancel, pluginID: provider.PluginID, version: provider.Version}
		s.inboxes[ref] = current
	}
	config, err := readConfig(s.home)
	s.mu.Unlock()
	if err != nil {
		return provider, instanceConfig{}, nil, credentialStatus{}, current, err
	}
	instance, found := configured(config, provider, ref)
	if !found || (requireInbox && !instance.Enabled) {
		return provider, instance, nil, credentialStatus{}, current, nil
	}
	credential, status, err := s.credential(ctx, provider, ref.Instance)
	return provider, instance, credential, status, current, err
}

func (s *Service) Refresh(ctx context.Context, ref Ref) (Inbox, error) {
	provider, instance, credential, _, state, err := s.ready(ctx, ref, true)
	if err != nil {
		return Inbox{}, err
	}
	if credential == nil || state.ctx.Err() != nil {
		return s.inboxSnapshot(ctx, ref, false)
	}
	s.mu.Lock()
	done := state.done
	if done == nil && time.Since(state.lastRefresh) >= 10*time.Second && state.ctx.Err() == nil {
		finished := make(chan struct{})
		if s.background.start(s.ctx, func() {
			s.runRefresh(ref, provider, instance, credential, state, finished)
		}) {
			done, state.done = finished, finished
			state.lastRefresh = time.Now()
		}
	}
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return Inbox{}, ctx.Err()
		}
	}
	return s.inbox(ctx, ref)
}

func (s *Service) runRefresh(ref Ref, provider plugins.Source, instance instanceConfig, credential *store.Credential, state *inboxState, done chan struct{}) {
	defer close(done)
	s.publishInbox(ref, state, true)
	ctx, cancel := context.WithTimeout(state.ctx, inboxRefreshTimeout)
	defer cancel()
	raw, err := s.registry.SourceCall(ctx, provider, pluginv1.Operation_OPERATION_LIST, map[string]any{
		"source": ref.Provider, "settings": instance.Settings, "credential": credential, "supportsListProjects": true,
	}, nil)
	var issues []protocol.SourceIssue
	var projects []protocol.SourceProject
	if err == nil {
		issues, projects, err = decodeInboxList(raw)
	}
	s.mu.Lock()
	if state.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	state.done = nil
	if err == nil {
		now := time.Now().UnixMilli()
		state.found, state.projects, state.refreshedAt, state.problem = issues, projects, &now, nil
	} else {
		state.problem = inboxRefreshProblem(err)
	}
	s.mu.Unlock()
	if err == nil && s.automatic != nil {
		s.automatic.Accept(s.ctx, ref)
	}
	s.publishInbox(ref, state, true)
}

func inboxRefreshProblem(err error) *plugin.Problem {
	var problem *plugin.Problem
	if errors.As(err, &problem) {
		return problem
	}
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded {
		return &plugin.Problem{Code: "request-failed", Message: "工作项同步超时，请稍后重试"}
	}
	return &plugin.Problem{Code: "request-failed", Message: err.Error()}
}

// Older plugins return an array. Plugins that know their configured projects can include
// those separately so projects stay visible even when they have no work items in the inbox.
func decodeInboxList(raw json.RawMessage) ([]protocol.SourceIssue, []protocol.SourceProject, error) {
	var result struct {
		Items    []json.RawMessage
		Projects []protocol.SourceProject
	}
	if err := json.Unmarshal(raw, &result.Items); err != nil {
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, nil, errors.New("invalid source issue list")
		}
	}
	if result.Items == nil {
		return nil, nil, errors.New("invalid source issue list")
	}
	projects := make([]protocol.SourceProject, 0, len(result.Projects))
	seenProjects := make(map[string]bool, len(result.Projects))
	addProject := func(project protocol.SourceProject) {
		if project.ID == "" || protocol.ClipText(project.ID, 160) != project.ID || seenProjects[project.ID] {
			return
		}
		project.Name = protocol.ClipText(project.Name, 200)
		projects = append(projects, project)
		seenProjects[project.ID] = true
	}
	for _, project := range result.Projects {
		addProject(project)
	}
	var issues []protocol.SourceIssue
	seenIssues := map[string]bool{}
	for _, row := range result.Items {
		if len(issues) == 200 {
			break
		}
		var issue protocol.SourceIssue
		if json.Unmarshal(row, &issue) != nil || seenIssues[issue.Key] {
			continue
		}
		issue.Title = protocol.ClipText(issue.Title, 200)
		issue.AutoInvestigation = nil
		if issue.Valid() {
			issues = append(issues, issue)
			seenIssues[issue.Key] = true
			if result.Projects == nil && issue.Project != nil {
				addProject(*issue.Project)
			}
		}
	}
	return issues, projects, nil
}

func (s *Service) SetDismissed(ctx context.Context, ref Ref, key string, dismissed bool) (Inbox, error) {
	if _, err := s.provider(ref.Provider); err != nil {
		return Inbox{}, err
	}
	if err := s.db.SetSourceIssueDismissed(ctx, ref.Provider, ref.Instance, key, dismissed); err != nil {
		return Inbox{}, err
	}
	inbox, err := s.inbox(ctx, ref)
	if err == nil {
		s.inboxChanged(inbox)
	}
	return inbox, err
}

func (s *Service) PluginChanged(id string) {
	s.mu.Lock()
	for ref, state := range s.inboxes {
		if state.pluginID == id {
			s.reset(ref)
		}
	}
	s.mu.Unlock()
	s.background.start(s.ctx, func() {
		list, err := s.registry.Sources()
		if err != nil {
			return
		}
		config, err := readConfig(s.home)
		if err != nil {
			return
		}
		for _, provider := range list {
			if provider.PluginID != id {
				continue
			}
			for _, instance := range s.describe(s.ctx, provider, config).Instances {
				if instance.ready {
					s.queueInboxRefresh(Ref{provider.ID, instance.Instance})
				}
			}
		}
	})
}
