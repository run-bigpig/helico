package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"helico/internal/attachments"
	"helico/internal/plugins"
	"helico/internal/protocol"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

type Ref struct {
	Provider string `json:"provider"`
	Instance string `json:"instance"`
}

func (ref Ref) Valid() bool {
	return protocol.SourceID.MatchString(ref.Provider) && protocol.SourceID.MatchString(ref.Instance)
}

type SettingsUpdate struct {
	Ref
	Settings map[string]string
	Enabled  *bool
}

type credentialStatus struct {
	Configured bool    `json:"configured"`
	Source     *string `json:"source"`
	Account    *string `json:"account"`
}

type sourceInstance struct {
	Instance          string                 `json:"instance"`
	Enabled           bool                   `json:"enabled"`
	Settings          map[string]string      `json:"settings"`
	ToolScopes        []string               `json:"toolScopes,omitempty"`
	Credential        credentialStatus       `json:"credential"`
	AutoInvestigation *AutoInvestigationInfo `json:"autoInvestigation,omitempty"`
	ready             bool
}

type Descriptor struct {
	Provider      string                       `json:"provider"`
	Name          string                       `json:"name"`
	HasWriteTools bool                         `json:"hasWriteTools,omitempty"`
	Settings      []json.RawMessage            `json:"settings"`
	Instances     []sourceInstance             `json:"instances"`
	InboxFilters  *protocol.SourceInboxFilters `json:"inboxFilters,omitempty"`
}

type settingField struct {
	Key             string
	Required        bool
	Default         *string
	BindsCredential bool
}

type Service struct {
	ctx          context.Context
	home         string
	registry     *plugins.Registry
	db           *store.Store
	attachments  *attachments.Store
	credentials  *store.Credentials
	changed      func()
	inboxChanged func(Inbox)
	automatic    *AutomaticInvestigations
	background   backgroundTasks
	mu           sync.Mutex
	flows        map[string]*loginFlow
	inboxes      map[Ref]*inboxState
}

func New(ctx context.Context, home string, db *store.Store, registry *plugins.Registry, credentials *store.Credentials, images *attachments.Store,
	changed func(), inboxChanged func(Inbox)) *Service {
	return &Service{ctx: ctx, home: home, db: db, attachments: images, registry: registry, credentials: credentials, changed: changed,
		inboxChanged: inboxChanged, flows: make(map[string]*loginFlow), inboxes: make(map[Ref]*inboxState)}
}

func (s *Service) provider(id string) (plugins.Source, error) {
	providers, err := s.registry.Sources()
	if err != nil {
		return plugins.Source{}, err
	}
	for _, provider := range providers {
		if provider.ID == id {
			return provider, nil
		}
	}
	return plugins.Source{}, &plugin.Problem{Code: "unknown", Message: fmt.Sprintf("no task source %q", id)}
}

func fields(provider plugins.Source) []settingField {
	result := make([]settingField, 0, len(provider.Settings))
	for _, definition := range provider.Settings {
		var field settingField
		if json.Unmarshal(definition, &field) == nil {
			result = append(result, field)
		}
	}
	return result
}

func defaults(provider plugins.Source) map[string]string {
	values := map[string]string{}
	for _, field := range fields(provider) {
		if field.Default != nil {
			values[field.Key] = *field.Default
		}
	}
	return values
}

func configured(config configFile, provider plugins.Source, ref Ref) (instanceConfig, bool) {
	values := defaults(provider)
	if saved, found := config.find(ref.Provider, ref.Instance); found {
		maps.Copy(values, saved.Settings)
		saved.Settings = values
		return saved, true
	}
	if ref.Instance != defaultInstance {
		return instanceConfig{}, false
	}
	for _, field := range fields(provider) {
		if field.Required && values[field.Key] == "" {
			return instanceConfig{}, false
		}
	}
	return instanceConfig{Provider: ref.Provider, Instance: ref.Instance, Settings: values, Enabled: true}, true
}

func (s *Service) credential(ctx context.Context, provider plugins.Source, instance string) (*store.Credential, credentialStatus, error) {
	if instance == defaultInstance && provider.Environment {
		params := map[string]string{"source": provider.ID}
		raw, err := s.registry.SourceCall(ctx, provider, pluginv1.Operation_OPERATION_ENV_CREDENTIAL, params, nil)
		if err != nil {
			return nil, credentialStatus{}, err
		}
		var fromEnv *store.Credential
		if json.Unmarshal(raw, &fromEnv) != nil || fromEnv != nil && (fromEnv.Kind == "" || fromEnv.Payload == nil) {
			return nil, credentialStatus{}, errors.New("invalid environment credential")
		}
		if fromEnv != nil {
			source := "env"
			return fromEnv, credentialStatus{Configured: true, Source: &source}, nil
		}
	}
	record, err := s.credentials.Get(provider.ID, instance)
	if err != nil || record == nil {
		return nil, credentialStatus{}, err
	}
	source := "store"
	return &record.Credential, credentialStatus{Configured: true, Source: &source, Account: record.Account}, nil
}

type InstanceCredential struct {
	Instance string
	store.Credential
}

// CredentialsFor is for local consumers of the integration, including GitHub pull requests and stars.
func (s *Service) CredentialsFor(ctx context.Context, id string) []InstanceCredential {
	provider, err := s.provider(id)
	if err != nil {
		return nil
	}
	config, err := readConfig(s.home)
	if err != nil {
		return nil
	}
	instances := []string{defaultInstance}
	for _, raw := range config.Instances {
		var entry instanceConfig
		if json.Unmarshal(raw, &entry) == nil && entry.Provider == id && protocol.SourceID.MatchString(entry.Instance) &&
			!slices.Contains(instances, entry.Instance) {
			instances = append(instances, entry.Instance)
		}
	}
	var result []InstanceCredential
	for _, instance := range instances {
		if credential, _, err := s.credential(ctx, provider, instance); err == nil && credential != nil {
			result = append(result, InstanceCredential{Instance: instance, Credential: *credential})
		}
	}
	return result
}

func (s *Service) describe(ctx context.Context, provider plugins.Source, config configFile) Descriptor {
	result := Descriptor{Provider: provider.ID, Name: provider.Name, InboxFilters: provider.InboxFilters, HasWriteTools: slices.ContainsFunc(provider.Tools, func(tool plugin.Tool) bool { return tool.Access == "write" }), Settings: provider.Settings, Instances: []sourceInstance{}}
	instances := []instanceConfig{}
	if _, found := config.find(provider.ID, defaultInstance); !found {
		instances = append(instances, instanceConfig{
			Provider: provider.ID, Instance: defaultInstance, Enabled: true, Settings: map[string]string{},
		})
	}
	for _, raw := range config.Instances {
		var instance instanceConfig
		if json.Unmarshal(raw, &instance) == nil && instance.Provider == provider.ID && protocol.SourceID.MatchString(instance.Instance) && instance.Settings != nil {
			instances = append(instances, instance)
		}
	}
	for _, instance := range instances {
		values := defaults(provider)
		maps.Copy(values, instance.Settings)
		credential, status, _ := s.credential(ctx, provider, instance.Instance)
		_, valid := configured(config, provider, Ref{provider.ID, instance.Instance})
		info := sourceInstance{Instance: instance.Instance, Enabled: instance.Enabled, Settings: values, Credential: status, ToolScopes: instance.ToolGrant.allowed(provider, values, credential),
			ready: valid && instance.Enabled && status.Configured}
		if s.automatic != nil {
			auto := s.automatic.Info(ctx, Ref{provider.ID, instance.Instance})
			info.AutoInvestigation = &auto
		}
		result.Instances = append(result.Instances, info)
	}
	return result
}

func (s *Service) List(ctx context.Context) ([]Descriptor, error) {
	providers, err := s.registry.Sources()
	if err != nil {
		return nil, err
	}
	config, err := readConfig(s.home)
	if err != nil {
		return nil, err
	}
	result := make([]Descriptor, 0, len(providers))
	for _, provider := range providers {
		result = append(result, s.describe(ctx, provider, config))
	}
	return result, nil
}

func (s *Service) SaveSettings(ctx context.Context, update SettingsUpdate) (Descriptor, error) {
	provider, err := s.provider(update.Provider)
	if err != nil {
		return Descriptor{}, err
	}
	raw, err := s.registry.SourceCall(ctx, provider, pluginv1.Operation_OPERATION_NORMALIZE_SETTINGS, map[string]any{
		"source": update.Provider, "settings": update.Settings,
	}, nil)
	if err != nil {
		return Descriptor{}, err
	}
	var normalized map[string]string
	if json.Unmarshal(raw, &normalized) != nil || normalized == nil {
		return Descriptor{}, errors.New("invalid normalized source settings")
	}
	allowed := map[string]bool{}
	for _, field := range fields(provider) {
		allowed[field.Key] = true
		if field.Required && normalized[field.Key] == "" {
			return Descriptor{}, &plugin.Problem{Code: "invalid-settings", Message: "missing source setting: " + field.Key}
		}
	}
	for _, value := range normalized {
		if len([]rune(value)) > 4000 {
			return Descriptor{}, errors.New("unexpected normalized source setting")
		}
	}
	if err := s.saveConfig(ctx, provider, update, normalized, allowed); err != nil {
		return Descriptor{}, err
	}
	config, err := readConfig(s.home)
	if err != nil {
		return Descriptor{}, err
	}
	s.changed()
	s.NotifyInbox(update.Ref)
	s.queueInboxRefresh(update.Ref)
	return s.describe(ctx, provider, config), nil
}

func (s *Service) saveConfig(ctx context.Context, provider plugins.Source, update SettingsUpdate, values map[string]string, allowed map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := s.provider(update.Provider)
	if err != nil {
		return err
	}
	if current.PluginID != provider.PluginID || current.Version != provider.Version {
		return &plugin.Problem{Code: "changing", Message: "source changed while saving settings"}
	}
	config, err := readConfig(s.home)
	if err != nil {
		return err
	}
	previous, found := config.find(update.Provider, update.Instance)
	prior, _ := configured(config, provider, update.Ref)
	enabled := !found || previous.Enabled
	if update.Enabled != nil {
		enabled = *update.Enabled
	}
	rebound := false
	for _, field := range fields(provider) {
		if field.BindsCredential && prior.Settings[field.Key] != values[field.Key] {
			rebound = true
			break
		}
	}
	// A plugin can retire a field while still reading earlier settings.
	for key, value := range values {
		if !allowed[key] {
			old, exists := previous.Settings[key]
			if !exists || value != old {
				return errors.New("unexpected normalized source setting")
			}
			if rebound {
				delete(values, key)
			}
		}
	}
	var record *store.CredentialRecord
	if rebound {
		record, err = s.credentials.Get(update.Provider, update.Instance)
		if err != nil {
			return err
		}
		if record != nil {
			if err := s.credentials.Set(update.Provider, update.Instance, nil); err != nil {
				return err
			}
		}
	}
	next := instanceConfig{Provider: update.Provider, Instance: update.Instance, Enabled: enabled, Settings: values}
	if !rebound {
		next.ToolGrant = previous.ToolGrant
	}
	if err := config.save(s.home, next); err != nil {
		if record != nil {
			return errors.Join(err, s.credentials.Set(update.Provider, update.Instance, record))
		}
		return err
	}
	s.reset(update.Ref)
	return nil
}

func (s *Service) Disconnect(ref Ref) error {
	if _, err := s.provider(ref.Provider); err != nil {
		return err
	}
	err := s.disconnect(ref)
	if err == nil {
		s.changed()
		s.NotifyInbox(ref)
	}
	return err
}

func (s *Service) disconnect(ref Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	config, err := readConfig(s.home)
	if err != nil {
		return err
	}
	instance, found := config.find(ref.Provider, ref.Instance)
	record, err := s.credentials.Get(ref.Provider, ref.Instance)
	if err != nil {
		return err
	}
	if err := s.credentials.Set(ref.Provider, ref.Instance, nil); err != nil {
		return err
	}
	if found && instance.ToolGrant != nil {
		instance.ToolGrant = nil
		if err := config.save(s.home, instance); err != nil {
			return errors.Join(err, s.credentials.Set(ref.Provider, ref.Instance, record))
		}
	}
	s.reset(ref)
	return nil
}
