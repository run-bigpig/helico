package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/process"
	"helico/internal/protocol"
	"helico/internal/store"
)

const quickTimeout = 120 * time.Second

type quickAnswer struct {
	Text  string  `json:"text"`
	Model *string `json:"model"`
}

func (s *Server) askQuick(ctx context.Context, agent, prompt string, picked *string, provider *modelProviderLaunch, tracking quickTracking) (quickAnswer, error) {
	select {
	case s.quickRequests <- struct{}{}:
		defer func() { <-s.quickRequests }()
	case <-ctx.Done():
		return quickAnswer{}, ctx.Err()
	}
	if provider != nil {
		switch provider.route.SmallJobs {
		case "off":
			return quickAnswer{}, protocol.Reject("model-provider-small-jobs-off",
				"服务商「"+provider.route.Name+"」设置了不做标题、翻译这类小任务")
		case "provider":
			started := time.Now()
			job, err := s.beginQuickJob(ctx, tracking, agent, &provider.route.SmallModel, started, true)
			if err != nil {
				return quickAnswer{}, err
			}
			answer, metering, err := askQuickProvider(ctx, prompt, *provider)
			s.finishQuickJob(job, accounts.Ref{Agent: agent}, nil, started, metering, true, err)
			return answer, err
		}
	}
	var catalog *chatCatalog
	switch agent {
	case "codex":
		catalog = s.readCodexCatalog(ctx, nil)
	case "claude":
		catalog = s.readClaudeCatalog(ctx, nil)
	case "cursor":
		catalog = s.readCursorCatalog(ctx)
	default:
		return quickAnswer{}, protocol.Reject("quick-unsupported", agent+" takes no one-off requests")
	}
	model := pickQuickModel(agent, picked, catalog)
	id, env, err := s.prepareAgentAccount(agent, nil)
	if err != nil {
		return quickAnswer{}, err
	}
	ref := accounts.Ref{Agent: agent, ID: id}
	account, _ := s.usageAutomationAccount(ref)
	identity := account.Email
	if agent == "codex" {
		if auth, ok := s.usageCreditCredentials(ref); ok {
			identity = auth.email()
		}
	}
	started := time.Now()
	job, err := s.beginQuickJob(ctx, tracking, agent, model, started, false)
	if err != nil {
		return quickAnswer{}, err
	}
	text, metering, err := s.runQuichelico(ctx, agent, prompt, model, env)
	s.finishQuickJob(job, ref, identity, started, metering, false, err)
	return quickAnswer{Text: text, Model: model}, err
}

func pickQuickModel(agent string, picked *string, catalog *chatCatalog) *string {
	if picked != nil && (catalog == nil || slices.ContainsFunc(catalog.Models, func(item chatModel) bool { return item.ID == *picked })) {
		return picked
	}
	if catalog == nil {
		return nil
	}
	preferred := []string{"-luna", "mini", "nano"}
	switch agent {
	case "claude":
		preferred = []string{"haiku"}
	case "cursor":
		preferred = []string{"flash", "haiku", "nano", "mini"}
	}
	for _, name := range preferred {
		for _, model := range catalog.Models {
			matches := strings.Contains(model.ID, name)
			if agent == "claude" {
				matches = model.ID == name
			} else if name == "-luna" {
				matches = strings.HasSuffix(model.ID, name)
			}
			if matches {
				return &model.ID
			}
		}
	}
	return nil
}

func askQuickProvider(parent context.Context, prompt string, launch modelProviderLaunch) (quickAnswer, *usageMetering, error) {
	route := launch.route
	target := providerRequestTarget{Wire: route.Wire, Base: strings.TrimRight(route.BaseURL, "/"), Auth: "auth_token"}
	if target.Wire == "anthropic" {
		target.Base = anthropicProviderBase(route.BaseURL) + "/v1"
		if route.Anthropic != nil {
			target.Auth = route.Anthropic.Auth
		}
	}
	ctx, cancel := context.WithTimeout(parent, quickTimeout)
	defer cancel()
	response, data := requestProviderPrompt(ctx, target, launch.apiKey, route.SmallModel, prompt, route.Headers, 8192)
	if !response.OK {
		message := "the provider did not answer"
		if response.Message != nil {
			message = *response.Message
		}
		return quickAnswer{}, nil, protocol.Reject("quick-failed", message)
	}
	metering := providerQuickMetering(target.Wire, data, route.SmallModel)
	text, err := quickProviderText(target.Wire, data)
	if err != nil {
		return quickAnswer{}, metering, protocol.Reject("quick-failed", *providerFailure("回应不是 JSON："+string(data), launch.apiKey))
	}
	if text == "" {
		return quickAnswer{}, metering, protocol.Reject("quick-failed", "the provider gave no answer")
	}
	return quickAnswer{Text: text, Model: &route.SmallModel}, metering, nil
}

func providerQuickMetering(wire string, raw []byte, model string) *usageMetering {
	var reply struct {
		Usage struct {
			Input      *int64 `json:"input_tokens"`
			Output     *int64 `json:"output_tokens"`
			Prompt     *int64 `json:"prompt_tokens"`
			Completion *int64 `json:"completion_tokens"`
		}
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil
	}
	input, output := reply.Usage.Input, reply.Usage.Output
	if wire == "openai-chat" {
		input, output = reply.Usage.Prompt, reply.Usage.Completion
	}
	if input == nil || output == nil || *input < 0 || *output < 0 {
		return nil
	}
	return &usageMetering{Models: []store.UsageModelTokens{{Model: &model, Input: *input, Output: *output}}, Calls: new(1)}
}

func quickProviderText(wire string, raw []byte) (string, error) {
	type part struct{ Text string }
	var response struct {
		Content    []part
		OutputText *string `json:"output_text"`
		Output     []struct{ Content []part }
		Choices    []struct{ Message struct{ Content string } }
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return "", err
	}
	if wire == "openai-chat" {
		if len(response.Choices) == 0 {
			return "", nil
		}
		return strings.TrimSpace(response.Choices[0].Message.Content), nil
	}
	if wire == "openai-responses" && response.OutputText != nil {
		return strings.TrimSpace(*response.OutputText), nil
	}
	var text strings.Builder
	for _, part := range response.Content {
		text.WriteString(part.Text)
	}
	for _, item := range response.Output {
		for _, part := range item.Content {
			text.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(text.String()), nil
}

func quichelicoArgs(agent string, model *string, answer string) []string {
	var args []string
	if agent == "codex" {
		args = []string{"exec", "--json"}
		if model != nil {
			args = append(args, "-m", *model)
		}
		args = append(args, "-c", `model_reasoning_effort="low"`, "-s", "read-only",
			"--skip-git-repo-check", "--ephemeral", "-o", answer, "--", "-")
	} else {
		args = []string{"-p"}
		if model != nil {
			args = append(args, "--model", *model)
		}
		args = append(args, "--output-format", "json", "--tools", "", "--strict-mcp-config",
			"--no-session-persistence", "--disable-slash-commands")
	}
	return args
}

func (s *Server) runQuichelico(parent context.Context, agent, prompt string, model *string, env map[string]string) (string, *usageMetering, error) {
	release, err := s.admitAgentCLI(agent)
	if err != nil {
		return "", nil, err
	}
	defer release()
	dir, err := os.MkdirTemp("", "helico-quick-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(dir)
	answer := filepath.Join(dir, "answer.md")
	args := quichelicoArgs(agent, model, answer)
	ctx, cancel := context.WithTimeout(parent, quickTimeout)
	defer cancel()
	program := agent
	var stdin *strings.Reader
	if agent == "cursor" {
		var prefix []string
		program, prefix, err = requireCursor(ctx, s.home)
		if err != nil {
			return "", nil, err
		}
		args = append(prefix, "-p")
		if model != nil {
			args = append(args, "--model", *model)
		}
		args = append(args, "--output-format", "json", "--mode", "ask", "--trust", "--", prompt)
	} else {
		stdin = strings.NewReader(prompt)
	}
	command := exec.CommandContext(ctx, program, args...)
	command.Dir, command.WaitDelay = dir, time.Second
	if stdin != nil {
		command.Stdin = stdin
	}
	if len(env) != 0 {
		command.Env = command.Environ()
		for key, value := range env {
			command.Env = append(command.Env, key+"="+value)
		}
	}
	process.HideConsole(command)
	stdout, stderr := process.LimitedBuffer{Limit: 16 << 20}, process.LimitedBuffer{Limit: 32 << 10}
	command.Stdout, command.Stderr = &stdout, &stderr
	// On Windows a helper may keep an inherited pipe open after the CLI has exited.
	// A complete reply from a successful process can still be read from the captured output.
	runErr := command.Run()
	var metering *usageMetering
	var reportedFailure bool
	if !stdout.Overflow {
		switch agent {
		case "codex":
			metering, reportedFailure = codexQuickMetering(stdout.String(), model)
		case "claude":
			metering = parseClaudeMetering(stdout.Bytes(), model)
		case "cursor":
			metering = parseCursorQuickMetering(stdout.Bytes(), model)
		}
	}
	if runErr != nil && (!errors.Is(runErr, exec.ErrWaitDelay) || ctx.Err() != nil) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", metering, protocol.Reject("quick-timeout", "the agent took too long")
		}
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = fmt.Sprint(runErr)
		}
		if at := strings.LastIndexByte(message, '\n'); at >= 0 {
			message = message[at+1:]
		}
		return "", metering, protocol.Reject("quick-failed", message)
	}
	if stdout.Overflow {
		return "", nil, protocol.Reject("quick-failed", "回应太大")
	}
	if reportedFailure {
		return "", metering, protocol.Reject("quick-failed", "the agent failed")
	}
	var text string
	if agent == "codex" {
		body, err := os.ReadFile(answer)
		if err == nil {
			text = string(body)
		}
	} else {
		var reply struct {
			Result  string
			IsError bool `json:"is_error"`
		}
		if json.Unmarshal(stdout.Bytes(), &reply) == nil {
			if reply.IsError {
				message := reply.Result
				if message == "" {
					message = "the agent failed"
				}
				return "", metering, protocol.Reject("quick-failed", message)
			}
			text = reply.Result
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", metering, protocol.Reject("quick-failed", "the agent gave no answer")
	}
	return text, metering, nil
}
