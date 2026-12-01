package core

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

const modelProviderCredential = "model-provider"

type providerAnthropic struct {
	BaseURL string            `json:"baseUrl"`
	Auth    string            `json:"auth"`
	Env     map[string]string `json:"env"`
}

type providerOpenAI struct {
	ChatURL      *string `json:"chatUrl"`
	ResponsesURL *string `json:"responsesUrl"`
}

type providerEndpoints struct {
	Anthropic *providerAnthropic `json:"anthropic"`
	OpenAI    *providerOpenAI    `json:"openai"`
}

type providerModel struct {
	ID                 string   `json:"id"`
	Label              *string  `json:"label"`
	ContextWindow      *int     `json:"contextWindow"`
	MaxOutput          *int     `json:"maxOutput"`
	Efforts            []string `json:"efforts"`
	ReasoningSummaries *bool    `json:"reasoningSummaries,omitempty"`
	Images             *bool    `json:"images,omitempty"`
}

type modelProviderConfig struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Preset string `json:"preset"`
	providerEndpoints
	Models       []providerModel   `json:"models"`
	DefaultModel *string           `json:"defaultModel"`
	SmallModel   *string           `json:"smallModel"`
	Agents       []string          `json:"agents"`
	Headers      map[string]string `json:"headers"`
	SmallJobs    string            `json:"smallJobs"`
	Revision     int               `json:"revision"`
	CreatedAt    int64             `json:"createdAt"`
	UpdatedAt    int64             `json:"updatedAt"`
}

type savedModelProvider struct {
	modelProviderConfig
	KeyRef *string `json:"keyRef"`
}

type modelProviderView struct {
	modelProviderConfig
	ModelsFromPreset bool `json:"modelsFromPreset"`
	HasKey           bool `json:"hasKey"`
}

type providerFile struct {
	Version   int                  `json:"version"`
	Providers []savedModelProvider `json:"providers"`
}

type modelProviderInput struct {
	ID     *string `json:"id"`
	Name   string  `json:"name"`
	Preset string  `json:"preset"`
	providerEndpoints
	Models       []providerModel   `json:"models"`
	DefaultModel string            `json:"defaultModel"`
	SmallModel   string            `json:"smallModel"`
	Agents       []string          `json:"agents"`
	APIKey       *string           `json:"apiKey"`
	Headers      map[string]string `json:"headers"`
	SmallJobs    *string           `json:"smallJobs"`
}

// The endpoints and models in packages/protocol/src/model-provider-presets.ts.
//
//go:embed model_provider_presets.json
var modelProviderPresetsJSON []byte

var modelProviderPresets = func() map[string]modelProviderConfig {
	var presets map[string]modelProviderConfig
	if err := json.Unmarshal(modelProviderPresetsJSON, &presets); err != nil {
		panic(err)
	}
	return presets
}()

func (s *Server) modelProviderFile() string {
	return filepath.Join(s.dataHome, "model-providers.json")
}

func (s *Server) readModelProviders() (providerFile, error) {
	file := providerFile{Version: 1, Providers: []savedModelProvider{}}
	raw, err := os.ReadFile(s.modelProviderFile())
	if errors.Is(err, os.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if json.Unmarshal(raw, &file) != nil || file.Version != 1 || file.Providers == nil {
		return file, errors.New("invalid model providers file")
	}
	return file, nil
}

func findModelProvider(file providerFile, id string) (int, error) {
	index := slices.IndexFunc(file.Providers, func(provider savedModelProvider) bool { return provider.ID == id })
	if index < 0 {
		return index, protocol.Reject("model-provider-unknown", "没有这个服务商")
	}
	return index, nil
}

func (s *Server) modelProviderKey(saved savedModelProvider) (string, error) {
	if saved.KeyRef == nil {
		return "", nil
	}
	record, err := s.credentials.Get(modelProviderCredential, *saved.KeyRef)
	if err != nil || record == nil {
		return "", err
	}
	return record.Payload["apiKey"], nil
}

func modelProviderViewOf(saved savedModelProvider, key string) modelProviderView {
	view := modelProviderView{modelProviderConfig: saved.modelProviderConfig, HasKey: key != "", ModelsFromPreset: saved.Models == nil}
	preset, isPreset := modelProviderPresets[view.Preset]
	if isPreset {
		view.providerEndpoints = preset.providerEndpoints
		if view.Models == nil {
			view.Models = preset.Models
		}
	}
	if view.Models == nil {
		view.Models = []providerModel{}
	}
	if view.Headers == nil {
		view.Headers = map[string]string{}
	}
	if view.SmallJobs == "" {
		view.SmallJobs = "provider"
	}
	pick := func(chosen, fallback *string) *string {
		for _, candidate := range []*string{chosen, fallback} {
			if candidate != nil && slices.ContainsFunc(view.Models, func(model providerModel) bool { return model.ID == *candidate }) {
				return candidate
			}
		}
		first := ""
		if len(view.Models) > 0 {
			first = view.Models[0].ID
		}
		return &first
	}
	view.DefaultModel = pick(view.DefaultModel, preset.DefaultModel)
	view.SmallModel = pick(view.SmallModel, preset.SmallModel)
	return view
}

func (s *Server) listModelProviders(file providerFile) []modelProviderView {
	views := make([]modelProviderView, 0, len(file.Providers))
	for _, provider := range file.Providers {
		key, err := s.modelProviderKey(provider)
		if err != nil {
			log.Printf("model provider credential %s: %v", provider.ID, err)
		}
		views = append(views, modelProviderViewOf(provider, key))
	}
	return views
}

func (s *Server) resolveModelProvider(id string) (modelProviderView, string, error) {
	s.modelProviderMu.Lock()
	defer s.modelProviderMu.Unlock()
	file, err := s.readModelProviders()
	if err != nil {
		return modelProviderView{}, "", err
	}
	index, err := findModelProvider(file, id)
	if err != nil {
		return modelProviderView{}, "", err
	}
	saved := file.Providers[index]
	key, err := s.modelProviderKey(saved)
	return modelProviderViewOf(saved, key), key, err
}

func normalizedProviderEndpoints(preset string, endpoints providerEndpoints) (providerEndpoints, error) {
	if preset != "custom" {
		if entry, found := modelProviderPresets[preset]; found {
			return entry.providerEndpoints, nil
		}
		return endpoints, invalid("invalid model provider preset")
	}
	if endpoints.Anthropic == nil && endpoints.OpenAI == nil {
		return endpoints, protocol.Reject("model-provider-endpoint-missing", "至少要填一个接口地址")
	}
	var addresses []*string
	if endpoint := endpoints.Anthropic; endpoint != nil {
		if endpoint.Auth != "api_key" && endpoint.Auth != "auth_token" || endpoint.Env == nil {
			return endpoints, invalid("invalid Anthropic provider endpoint")
		}
		for name, value := range endpoint.Env {
			switch name {
			case "API_TIMEOUT_MS", "ENABLE_TOOL_SEARCH", "CLAUDE_CODE_MAX_OUTPUT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW":
				if textLength(value) <= 200 && !strings.ContainsRune(value, '\x00') {
					continue
				}
			}
			return endpoints, invalid("invalid Claude Code provider environment option")
		}
		addresses = append(addresses, &endpoint.BaseURL)
	}
	if endpoint := endpoints.OpenAI; endpoint != nil {
		if endpoint.ChatURL == nil && endpoint.ResponsesURL == nil {
			return endpoints, invalid("the OpenAI endpoint has no address")
		}
		addresses = append(addresses, endpoint.ChatURL, endpoint.ResponsesURL)
	}
	for _, address := range addresses {
		if address == nil {
			continue
		}
		*address = strings.TrimSpace(*address)
		if problem := providerAddressProblem(*address); problem != "" {
			return endpoints, protocol.Reject("model-provider-insecure-url", problem)
		}
	}
	return endpoints, nil
}

func providerAddressProblem(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" || parsed.Scheme != "https" &&
		(parsed.Scheme != "http" || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, strings.ToLower(parsed.Hostname()))) {
		return "远程地址只接受 https://，http:// 只能连本机"
	}
	if parsed.User != nil || strings.ContainsAny(address, "?#") {
		return "接口地址不能包含凭据、查询参数或片段"
	}
	return ""
}

var providerHeaderName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,100}$")

func validProviderHeaders(headers map[string]string) bool {
	if len(headers) > 20 {
		return false
	}
	seen := make(map[string]bool, len(headers))
	for name, value := range headers {
		lower := strings.ToLower(name)
		switch lower {
		case "authorization", "proxy-authorization", "x-api-key", "host", "content-length", "content-type", "transfer-encoding", "connection":
			return false
		}
		if seen[lower] || !providerHeaderName.MatchString(name) || textLength(value) > 1000 || strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
		seen[lower] = true
	}
	return true
}

func validateProviderSelection(input *modelProviderInput) error {
	ids := make(map[string]bool, len(input.Models))
	for _, model := range input.Models {
		if ids[model.ID] {
			return protocol.Reject("model-provider-model-missing", "模型列表里有重复的名字")
		}
		ids[model.ID] = true
	}
	for _, model := range []string{input.DefaultModel, input.SmallModel} {
		if !ids[model] {
			return protocol.Reject("model-provider-model-missing", "模型 "+model+" 不在模型列表里")
		}
	}
	agents := uniqueChannelSettings(input.Agents)
	for _, agent := range agents {
		if _, _, supported := providerEndpointFor(input.providerEndpoints, agent); !supported {
			return protocol.Reject("model-provider-agent-unsupported", discussingAgentLabel(agent)+" 用不了这个服务商的接口")
		}
	}
	input.Agents = agents
	return nil
}

func providerEndpointFor(endpoints providerEndpoints, agent string) (wire, address string, found bool) {
	var preferred []string
	switch agent {
	case "claude":
		preferred = []string{"anthropic"}
	case "codex":
		preferred = []string{"openai-responses"}
	case "zcode":
		preferred = []string{"anthropic", "openai-chat", "openai-responses"}
	case "pi", "opencode", "dsh":
		preferred = []string{"openai-chat", "openai-responses", "anthropic"}
	}
	for _, wire := range preferred {
		switch wire {
		case "anthropic":
			if endpoints.Anthropic != nil {
				return wire, endpoints.Anthropic.BaseURL, true
			}
		case "openai-responses":
			if endpoints.OpenAI != nil && endpoints.OpenAI.ResponsesURL != nil {
				return wire, *endpoints.OpenAI.ResponsesURL, true
			}
		case "openai-chat":
			if endpoints.OpenAI != nil && endpoints.OpenAI.ChatURL != nil {
				return wire, *endpoints.OpenAI.ChatURL, true
			}
		}
	}
	return "", "", false
}

func providerAddresses(endpoint providerEndpoints) []string {
	addresses := []string{"", "", ""}
	if endpoint.Anthropic != nil {
		addresses[0] = endpoint.Anthropic.BaseURL
	}
	if endpoint.OpenAI != nil && endpoint.OpenAI.ChatURL != nil {
		addresses[1] = *endpoint.OpenAI.ChatURL
	}
	if endpoint.OpenAI != nil && endpoint.OpenAI.ResponsesURL != nil {
		addresses[2] = *endpoint.OpenAI.ResponsesURL
	}
	return addresses
}

func sameProviderModels(left, right []providerModel) bool {
	positive := func(value *bool) bool { return value != nil && *value }
	number := func(value *int) int {
		if value == nil {
			return 0
		}
		return *value
	}
	return slices.EqualFunc(left, right, func(a, b providerModel) bool {
		return a.ID == b.ID && sameText(a.Label, b.Label) && number(a.ContextWindow) == number(b.ContextWindow) &&
			number(a.MaxOutput) == number(b.MaxOutput) && slices.Equal(a.Efforts, b.Efforts) &&
			positive(a.ReasoningSummaries) == positive(b.ReasoningSummaries) && positive(a.Images) == positive(b.Images)
	})
}

func (s *Server) saveModelProvider(file providerFile, input modelProviderInput) (modelProviderView, error) {
	var saved savedModelProvider
	index := -1
	if input.ID != nil {
		var err error
		index, err = findModelProvider(file, *input.ID)
		if err != nil {
			return modelProviderView{}, err
		}
		saved = file.Providers[index]
	}
	endpoints, err := normalizedProviderEndpoints(input.Preset, input.providerEndpoints)
	if err != nil {
		return modelProviderView{}, err
	}
	input.providerEndpoints = endpoints
	oldKeyRef := saved.KeyRef
	var key string
	if input.APIKey != nil {
		key = *input.APIKey
	} else if index >= 0 {
		key, err = s.modelProviderKey(saved)
		if err != nil {
			return modelProviderView{}, err
		}
		if key == "" {
			return modelProviderView{}, protocol.Reject("model-provider-key-missing", "还没有填 API Key")
		}
		if !slices.Equal(providerAddresses(modelProviderViewOf(saved, key).providerEndpoints), providerAddresses(input.providerEndpoints)) {
			return modelProviderView{}, protocol.Reject("model-provider-key-missing", "换了接口地址，要重新填 API Key")
		}
	}
	if err := validateProviderSelection(&input); err != nil {
		return modelProviderView{}, err
	}
	if key == "" {
		return modelProviderView{}, protocol.Reject("model-provider-key-missing", "还没有填 API Key")
	}
	now := time.Now().UnixMilli()
	if index == -1 {
		var randomID [3]byte
		for {
			rand.Read(randomID[:])
			saved.ID = input.Preset + "-" + hex.EncodeToString(randomID[:])
			if !slices.ContainsFunc(file.Providers, func(provider savedModelProvider) bool { return provider.ID == saved.ID }) {
				break
			}
		}
		saved.CreatedAt = now
	}
	saved.UpdatedAt = now
	saved.Revision++
	saved.Name, saved.Preset, saved.Agents = input.Name, input.Preset, input.Agents
	saved.Models, saved.DefaultModel, saved.SmallModel = input.Models, &input.DefaultModel, &input.SmallModel
	if preset, found := modelProviderPresets[input.Preset]; found {
		saved.providerEndpoints = providerEndpoints{}
		if sameProviderModels(input.Models, preset.Models) {
			saved.Models = nil
			if sameText(saved.DefaultModel, preset.DefaultModel) {
				saved.DefaultModel = nil
			}
			if sameText(saved.SmallModel, preset.SmallModel) {
				saved.SmallModel = nil
			}
		}
	} else {
		saved.providerEndpoints = input.providerEndpoints
	}
	if input.Headers != nil {
		saved.Headers = maps.Clone(input.Headers)
	} else if saved.Headers == nil {
		saved.Headers = map[string]string{}
	}
	if input.SmallJobs != nil {
		saved.SmallJobs = *input.SmallJobs
	} else if saved.SmallJobs == "" {
		saved.SmallJobs = "provider"
	}
	if input.APIKey != nil {
		keyRef := fmt.Sprintf("%s.%d", saved.ID, saved.Revision)
		record := &store.CredentialRecord{Credential: store.Credential{Kind: modelProviderCredential, Payload: map[string]string{"apiKey": key}}, UpdatedAt: now}
		if err := s.credentials.Set(modelProviderCredential, keyRef, record); err != nil {
			return modelProviderView{}, err
		}
		saved.KeyRef = &keyRef
	}
	if index < 0 {
		file.Providers = append(file.Providers, saved)
	} else {
		file.Providers[index] = saved
	}
	if err := privatejson.Write(s.modelProviderFile(), file); err != nil {
		if input.APIKey != nil {
			_ = s.credentials.Set(modelProviderCredential, *saved.KeyRef, nil)
		}
		return modelProviderView{}, err
	}
	if oldKeyRef != nil && !sameText(oldKeyRef, saved.KeyRef) {
		_ = s.credentials.Set(modelProviderCredential, *oldKeyRef, nil)
	}
	s.broadcast("modelProviders.changed", map[string]any{"providers": s.listModelProviders(file)})
	return modelProviderViewOf(saved, key), nil
}

func (s *Server) removeModelProvider(file providerFile, id string) error {
	index, err := findModelProvider(file, id)
	if err != nil {
		return err
	}
	keyRef := file.Providers[index].KeyRef
	file.Providers = slices.Delete(file.Providers, index, index+1)
	if err := privatejson.Write(s.modelProviderFile(), file); err != nil {
		return err
	}
	if keyRef != nil {
		_ = s.credentials.Set(modelProviderCredential, *keyRef, nil)
	}
	s.broadcast("modelProviders.changed", map[string]any{"providers": s.listModelProviders(file)})
	return nil
}

func (s *Server) modelProviderCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(params)
	if fields == nil {
		return nil, issues.err()
	}
	var input modelProviderInput
	if method == "modelProviders.save" || method == "modelProviders.fetchModels" {
		var err error
		input, err = parseModelProviderInput(fields, method == "modelProviders.save")
		if err != nil {
			return nil, err
		}
	}
	if method == "modelProviders.fetchModels" {
		return s.fetchModelProviderModels(ctx, input)
	}
	var id string
	if method == "modelProviders.probe" || method == "modelProviders.remove" {
		id = issues.format(fields["id"], []any{"id"}, catalogProviderID, "regex")
		if err := issues.err(); err != nil {
			return nil, err
		}
	}
	if method == "modelProviders.probe" {
		provider, key, err := s.resolveModelProvider(id)
		if err != nil {
			return nil, err
		}
		if key == "" {
			return nil, protocol.Reject("model-provider-key-missing", "这个服务商还没有填 API Key")
		}
		return probeModelProvider(ctx, provider, key), nil
	}
	s.modelProviderMu.Lock()
	defer s.modelProviderMu.Unlock()
	file, err := s.readModelProviders()
	if err != nil {
		return nil, err
	}
	switch method {
	case "modelProviders.list":
		return s.listModelProviders(file), nil
	case "modelProviders.save":
		return s.saveModelProvider(file, input)
	default:
		return terminalOK, s.removeModelProvider(file, id)
	}
}
