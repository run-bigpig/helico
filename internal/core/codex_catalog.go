package core

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"helico/internal/agents/claude"
	"helico/internal/agents/codex"
	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
)

var catalogProviderID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

type chatModel struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Description   *string  `json:"description"`
	Efforts       []string `json:"efforts"`
	IsDefault     bool     `json:"isDefault"`
	AutoMode      bool     `json:"autoMode,omitempty"`
	Unlisted      bool     `json:"unlisted,omitempty"`
	DefaultEffort string   `json:"-"`
	ImageInput    bool     `json:"-"`
}

type chatCatalog struct {
	Models []chatModel `json:"models"`
}

type chatCatalogProblem struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (s *Server) chatCatalogProblemCall(params json.RawMessage) (*chatCatalogProblem, error) {
	var input struct{ Agent string }
	if json.Unmarshal(params, &input) != nil || !slices.Contains(agentKinds, input.Agent) {
		return nil, invalid("invalid agent")
	}
	if input.Agent == "dsh" {
		return s.dshCatalogProblem.Load(), nil
	}
	return nil, nil
}

func (s *Server) chatCatalogCall(ctx context.Context, params json.RawMessage) (*chatCatalog, error) {
	var input struct {
		Agent, ModelProvider string
		Account              *string
	}
	fields, err := object(params)
	if err != nil || json.Unmarshal(params, &input) != nil || !slices.Contains(agentKinds, input.Agent) ||
		fields["modelProvider"] != nil && !catalogProviderID.MatchString(input.ModelProvider) {
		return nil, invalid("invalid agent or model provider")
	}
	if fields["account"] != nil {
		if input.Account == nil || !agentAccountID.MatchString(*input.Account) || input.ModelProvider != "" {
			return nil, invalid("invalid account for this catalog")
		}
		if err := s.requireConversationAccount(input.Agent, *input.Account, nil); err != nil {
			return nil, err
		}
	}
	if input.ModelProvider != "" {
		if !supportedChatAgent(input.Agent) {
			return nil, nil
		}
		provider, _, _ := s.resolveModelProvider(input.ModelProvider)
		if _, _, found := providerEndpointFor(provider.providerEndpoints, input.Agent); !found || provider.DefaultModel == nil ||
			!slices.Contains(provider.Agents, input.Agent) {
			return nil, nil
		}
		route := modelProviderRoute{ProviderID: provider.ID, Models: provider.Models, DefaultModel: *provider.DefaultModel}
		return &chatCatalog{Models: route.catalog(input.Agent)}, nil
	}
	release, err := s.admitAgentCLI(input.Agent)
	if err != nil {
		return nil, err
	}
	defer release()
	switch input.Agent {
	case "claude":
		return s.readClaudeCatalog(ctx, input.Account), nil
	case "opencode":
		return s.readOpenCodeCatalog(ctx), nil
	case "codearts":
		return s.readCodeArtsCatalog(ctx), nil
	case "gemini":
		return s.readGeminiCatalog(ctx), nil
	case "kimi":
		return s.readKimiCatalog(ctx), nil
	case "codebuddy":
		return s.readCodeBuddyCatalog(ctx, input.Account), nil
	case "antigravity":
		return s.readAntigravityCatalog(ctx), nil
	case "cursor":
		return s.readCursorCatalog(ctx), nil
	case "zcode":
		return s.readZCodeCatalog(ctx), nil
	case "pi":
		return s.readPiCatalog(ctx), nil
	case "dsh":
		return s.readDSHCatalog(ctx), nil
	case "codex":
		return s.readCodexCatalog(ctx, input.Account), nil
	default:
		return nil, nil
	}
}

func (s *Server) readClaudeCatalog(ctx context.Context, account *string) *chatCatalog {
	s.claudeCatalogMu.Lock()
	defer s.claudeCatalogMu.Unlock()
	if s.claudeCatalog != nil && s.claudeCatalogAccount == s.effectiveAccount("claude", account) {
		return s.claudeCatalog
	}
	id, env, err := s.prepareAgentAccount("claude", account)
	if err != nil {
		return nil
	}
	if account != nil && id != *account {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions", "catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	s.claudeCatalog = withCatalogProbe(ctx, dir, "claude", claude.StreamArgs(), env, 20*time.Second, readClaudeCatalogFromProbe)
	s.claudeCatalogAccount = id
	return s.claudeCatalog
}

func (s *Server) readCodexCatalog(ctx context.Context, account *string) *chatCatalog {
	s.codexCatalogMu.Lock()
	defer s.codexCatalogMu.Unlock()
	if s.codexCatalog != nil && s.codexCatalogAccount == s.effectiveAccount("codex", account) {
		return s.codexCatalog
	}
	id, env, err := s.prepareAgentAccount("codex", account)
	if err != nil {
		return nil
	}
	if account != nil && id != *account {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	s.codexCatalog = probeCodexCatalog(ctx, dir, env)
	s.codexCatalogAccount = id
	return s.codexCatalog
}

// A model probe only initializes the protocol and reads the configured catalog.
func probeCodexCatalog(parent context.Context, dir string, env map[string]string) *chatCatalog {
	return withCatalogProbe(parent, dir, "codex", []string{"app-server"}, env, 10*time.Second, func(encoder *json.Encoder, scanner *bufio.Scanner) *chatCatalog {
		return readCodexCatalogFromProbe(dir, encoder, scanner)
	})
}

func withCatalogProbe(parent context.Context, dir, program string, args []string, env map[string]string, timeout time.Duration,
	read func(*json.Encoder, *bufio.Scanner) *chatCatalog) *chatCatalog {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil
	}
	command := exec.Command(program, args...)
	command.Dir, command.WaitDelay = dir, time.Second
	if len(env) > 0 {
		command.Env = command.Environ()
		for name, value := range env {
			command.Env = append(command.Env, name+"="+value)
		}
	}
	input, err := command.StdinPipe()
	if err != nil {
		return nil
	}
	defer input.Close()
	output, err := command.StdoutPipe()
	if err != nil {
		return nil
	}
	defer output.Close()
	stop, release, err := daemon.StartStdioProcess(command)
	if err != nil {
		return nil
	}
	stopIO := context.AfterFunc(ctx, func() {
		_ = input.Close()
		_ = output.Close()
	})
	defer stopIO()
	defer func() {
		_ = stop(true)
		_ = command.Wait()
		release()
	}()
	encoder := json.NewEncoder(input)
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	return read(encoder, scanner)
}

func readClaudeCatalogFromProbe(encoder *json.Encoder, scanner *bufio.Scanner) *chatCatalog {
	if err := encoder.Encode(claude.Request("helico-init", "initialize", nil)); err != nil {
		return nil
	}
	driver := newChatDriver("claude", "")
	for scanner.Scan() {
		var frame claude.Frame
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Type != "control_response" || frame.Response.ID != "helico-init" {
			continue
		}
		driver.claudeResponded(frame.Response, 0)
		models, _ := driver.items["state"]["models"].([]chatModel)
		if len(models) != 0 {
			return &chatCatalog{Models: models}
		}
		break
	}
	return nil
}

func readCodexCatalogFromProbe(dir string, encoder *json.Encoder, scanner *bufio.Scanner) *chatCatalog {
	readReply := func(id string) *jsonrpc.Frame {
		for scanner.Scan() {
			var frame jsonrpc.Frame
			if json.Unmarshal(scanner.Bytes(), &frame) == nil && frame.Method == "" && jsonrpc.ID(frame.ID) == id {
				return &frame
			}
		}
		return nil
	}
	if err := encoder.Encode(codex.Initialize()); err != nil {
		return nil
	}
	if initialized := readReply("helico-init"); initialized == nil || initialized.Error != nil {
		return nil
	}
	if err := encoder.Encode(jsonrpc.Request("", "initialized", nil)); err != nil {
		return nil
	}
	if err := encoder.Encode(jsonrpc.Request("helico-models", "model/list", map[string]any{})); err != nil {
		return nil
	}
	models := readReply("helico-models")
	if models == nil || models.Error != nil {
		return nil
	}
	var configured string
	if err := encoder.Encode(jsonrpc.Request("helico-config", "config/read", map[string]string{"cwd": dir})); err == nil {
		if response := readReply("helico-config"); response != nil && response.Error == nil {
			configured = codex.ConfiguredModel(response.Result)
		}
	}
	return codexModelList(models.Result, configured)
}

func codexModelList(raw json.RawMessage, configured string) *chatCatalog {
	models := codex.Models(raw, configured)
	if len(models) == 0 {
		return nil
	}
	catalog := &chatCatalog{Models: make([]chatModel, 0, len(models))}
	for _, model := range models {
		catalog.Models = append(catalog.Models, chatModel{
			ID: model.ID, Label: model.Label, Description: model.Description, Efforts: model.Efforts,
			IsDefault: model.IsDefault, DefaultEffort: model.DefaultEffort,
		})
	}
	return catalog
}
