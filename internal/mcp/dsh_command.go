package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func registerDSHCommandTools(server *sdk.Server, options BuiltinOptions, jobs *dshJobs) bool {
	var shells []string
	switch runtime.GOOS {
	case "windows":
		shells = []string{"pwsh"}
	case "linux", "darwin":
		shells = []string{"bash", "pwsh"}
	default:
		return false
	}
	registered := false
	for _, shell := range shells {
		program, err := exec.LookPath(shell)
		if runtime.GOOS == "windows" && (err != nil || strings.Contains(strings.ToLower(filepath.ToSlash(program)), "/windowsapps/")) {
			program, err = exec.LookPath("powershell.exe")
		}
		if err != nil || !filepath.IsAbs(program) {
			continue
		}
		program, err = filepath.EvalSymlinks(program)
		if err != nil {
			continue
		}
		text := map[string]string{"type": "string"}
		server.AddTool(&sdk.Tool{
			Name: shell, Description: "Run a " + shell + " command and return its output and exit code. " +
				"Set workdir to the project directory. Set run_in_background to return a job ID immediately. " +
				"A running command also becomes a background job if the foreground wait expires. A command with wider permissions may require approval.",
			InputSchema: toolSchema(map[string]any{
				"command": text, "description": text, "workdir": text, "justification": text,
				"timeoutMs":           map[string]any{"type": "integer", "minimum": 1, "maximum": 600000},
				"run_in_background":   map[string]string{"type": "boolean"},
				"sandbox_permissions": map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "danger-full-access"}},
			}, "command", "description"),
		}, serveDSHCommand(options, shell, program, jobs))
		registered = true
	}
	return registered
}

func serveDSHCommand(options BuiltinOptions, shell, program string, jobs *dshJobs) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input protocol.DSHCommand
		if err := json.Unmarshal(request.Params.Arguments, &input); err != nil || input.ApprovalID != "" {
			return toolText("Invalid shell command.", true), nil
		}
		input.Shell = shell
		if input.SandboxPermissions == "danger-full-access" {
			id := uuid.NewString()
			approval, err := awaitDSHInteraction(ctx, options, "dshTools.approveCommand", protocol.DSHInteraction{RequestID: id, Command: &input})
			if err != nil {
				return dshInteractionError(ctx, err)
			}
			if approval.Outcome != "allowed" {
				return toolText("The command was declined.", true), nil
			}
			input.ApprovalID = id
		}
		var scope protocol.DSHCommandScope
		err := callDSHCore(ctx, options, "dshTools.commandScope", input, &scope)
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		output, err := jobs.run(ctx, scope, input, program)
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		return toolText(output, false), nil
	}
}

func executeDSHCommand(ctx context.Context, scope protocol.DSHCommandScope, shell, program, source string, stdout, stderr io.Writer, started func()) (int, error) {
	args := []string{"--noprofile", "--norc", "-c", source}
	if shell == "pwsh" {
		args = []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", source}
	}
	environment := serverEnvironment(os.Environ(), nil)
	for _, key := range []string{"HELICO_DSH", "HELICO_MODEL_PROVIDER_KEY", "BASH_ENV", "ENV", "WSL_INTEROP", "GIT_EXTERNAL_DIFF"} {
		delete(environment, envKey(key))
	}
	if scope.Mode == "read-only" {
		if runtime.GOOS != "windows" {
			environment["PATH"] = "/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin"
		}
		environment["GIT_OPTIONAL_LOCKS"] = "0"
		environment["GIT_PAGER"] = "cat"
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cleanup := func() error { return nil }
	if scope.Mode != "danger-full-access" {
		if scope.Mode != "read-only" && (scope.Mode != "workspace-write" || scope.Root == "") {
			return 0, errors.New("invalid DSH command sandbox scope")
		}
		var err error
		cmd, cleanup, err = dshSandboxCommand(ctx, scope, program, args, environment)
		if err != nil {
			return 0, err
		}
	}
	cmd.Dir, cmd.WaitDelay = scope.Workdir, 2*time.Second
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := runStdioWithStart(cmd, started)
	if cleanupErr := cleanup(); cleanupErr != nil {
		return 0, errors.Join(err, cleanupErr)
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

type dshCommandOutput struct {
	mu            sync.Mutex
	tail          []byte
	total, cursor int64
	spill         *os.File
	spillPath     string
	spillFailed   bool
}

const (
	dshCommandTailLimit  = 64 * 1024
	dshCommandSpillLimit = 64 * 1024 * 1024
)

func (output *dshCommandOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	output.total += int64(len(data))
	if output.total > dshCommandTailLimit && !output.spillFailed {
		output.appendSpill(data)
	}
	if len(data) >= dshCommandTailLimit {
		output.tail = append(output.tail[:0], data[len(data)-dshCommandTailLimit:]...)
		return len(data), nil
	}
	if overflow := len(output.tail) + len(data) - dshCommandTailLimit; overflow > 0 {
		copy(output.tail, output.tail[overflow:])
		output.tail = output.tail[:len(output.tail)-overflow]
	}
	output.tail = append(output.tail, data...)
	return len(data), nil
}

func (output *dshCommandOutput) appendSpill(data []byte) {
	if output.total > dshCommandSpillLimit {
		output.discardSpill()
		return
	}
	if output.spill == nil {
		file, err := os.CreateTemp("", "helico-dsh-output-*.log")
		if err != nil {
			output.spillFailed = true
			return
		}
		output.spill, output.spillPath = file, file.Name()
		if _, err := file.Write(output.tail); err != nil {
			output.discardSpill()
			return
		}
	}
	if _, err := output.spill.Write(data); err != nil {
		output.discardSpill()
	}
}

func (output *dshCommandOutput) discardSpill() {
	output.spillFailed = true
	if output.spill != nil {
		_ = output.spill.Close()
		output.spill = nil
	}
	if output.spillPath != "" {
		_ = os.Remove(output.spillPath)
		output.spillPath = ""
	}
}

func (output *dshCommandOutput) finish() {
	output.mu.Lock()
	defer output.mu.Unlock()
	if output.spill == nil {
		return
	}
	err := output.spill.Close()
	output.spill = nil
	if err != nil {
		output.discardSpill()
	}
}

func (output *dshCommandOutput) take(finished bool) string {
	output.mu.Lock()
	defer output.mu.Unlock()
	windowStart := output.total - int64(len(output.tail))
	lost := output.cursor < windowStart
	delta := output.tail[max(output.cursor-windowStart, 0):]
	end := len(delta)
	if !finished && end != 0 {
		start := end - 1
		for start > 0 && end-start < utf8.UTFMax && !utf8.RuneStart(delta[start]) {
			start--
		}
		if !utf8.FullRune(delta[start:end]) {
			end = start
		}
	}
	output.cursor = output.total - int64(len(delta)-end)
	text := strings.ToValidUTF8(string(delta[:end]), "�")
	if lost {
		path := output.spillPath
		if path == "" {
			path = "(unavailable)"
		}
		text = appendDSHStatus(text, "[output truncated; full output: "+path+"]")
	}
	return text
}
