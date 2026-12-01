package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func registerPiTools(server *sdk.Server, options BuiltinOptions) {
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
			if method == "tools/call" {
				call, ok := request.(*sdk.CallToolRequest)
				if ok && call.Params != nil {
					// File changes and commands check their exact operation in the core.
					switch call.Params.Name {
					case "write", "edit", "bash":
					default:
						if err := authorizePiMCP(ctx, options, protocol.DSHMCPCall{Server: "helico", Tool: call.Params.Name}); err != nil {
							return toolText(err.Error(), true), nil
						}
					}
				}
			}
			return next(ctx, method, request)
		}
	})
	text := map[string]string{"type": "string"}
	server.AddTool(&sdk.Tool{
		Name: "write", Description: "Create or replace a UTF-8 text file. Creates its parent directories when needed.",
		InputSchema: toolSchema(map[string]any{"path": text, "content": text}, "path", "content"),
	}, servePiFile(options))
	edit := toolSchema(map[string]any{"oldText": text, "newText": text}, "oldText", "newText")
	server.AddTool(&sdk.Tool{
		Name: "edit", Description: "Make exact text replacements in a UTF-8 file. Each oldText must be unique in the original file and must not overlap another edit.",
		InputSchema: toolSchema(map[string]any{"path": text, "edits": map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": edit}}, "path", "edits"),
	}, servePiFile(options))
	if program := piBash(); program != "" {
		server.AddTool(&sdk.Tool{
			Name: "bash", Description: "Run a Bash command in the current workspace and return its output.",
			InputSchema: toolSchema(map[string]any{"command": text, "timeout": map[string]string{"type": "number"}}, "command"),
		}, servePiBash(options, program))
	}
}

func callPiCore(ctx context.Context, options BuiltinOptions, method string, payload, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return callScopedCore(ctx, options.Home, options.Conversation, "pi-tools", options.PiStage, method, payload, result)
}

func authorizePiMCP(ctx context.Context, options BuiltinOptions, call protocol.DSHMCPCall) error {
	var allowed bool
	return callPiCore(ctx, options, "piTools.authorize", call, &allowed)
}

func servePiFile(options BuiltinOptions) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input protocol.PiFileChange
		if json.Unmarshal(request.Params.Arguments, &input) != nil {
			return toolText("Invalid Pi file change.", true), nil
		}
		var result protocol.DSHFileResult
		if err := callPiCore(ctx, options, "piTools.changeFile", input, &result); err != nil {
			return dshInteractionError(ctx, err)
		}
		if input.Content != nil {
			return toolText("Wrote "+result.Path, false), nil
		}
		return toolText(fmt.Sprintf("Applied %d edit(s) to %s", result.Replaced, result.Path), false), nil
	}
}

func piBash() string {
	if runtime.GOOS == "windows" {
		if git, err := exec.LookPath("git.exe"); err == nil && filepath.IsAbs(git) {
			program := filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe")
			if info, err := os.Stat(program); err == nil && info.Mode().IsRegular() {
				return program
			}
		}
	}
	program, err := exec.LookPath("bash")
	if err != nil || !filepath.IsAbs(program) {
		return ""
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Dir(program), filepath.Join(os.Getenv("SystemRoot"), "System32")) {
		return ""
	}
	return program
}

func servePiBash(options BuiltinOptions, program string) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			Command string   `json:"command"`
			Timeout *float64 `json:"timeout"`
		}
		if json.Unmarshal(request.Params.Arguments, &input) != nil ||
			input.Timeout != nil && (*input.Timeout <= 0 || *input.Timeout > 2147483.647) {
			return toolText("Invalid command or timeout.", true), nil
		}
		var scope protocol.DSHCommandScope
		if err := callPiCore(ctx, options, "piTools.commandScope", map[string]string{"command": input.Command}, &scope); err != nil {
			return dshInteractionError(ctx, err)
		}
		if input.Timeout != nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(*input.Timeout*float64(time.Second)))
			defer cancel()
		}
		var output dshCommandOutput
		code, err := executePiBash(ctx, scope, program, input.Command, &output)
		output.finish()
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		message := output.take(true)
		if code != 0 {
			message = appendDSHStatus(message, fmt.Sprintf("Command exited with code %d", code))
		}
		return toolText(message, code != 0), nil
	}
}

func executePiBash(ctx context.Context, scope protocol.DSHCommandScope, program, command string, output *dshCommandOutput) (int, error) {
	// Git Bash cannot initialize its MSYS signal pipe under the read-only
	// Windows token. pwd needs only the canonical directory supplied by core.
	if runtime.GOOS == "windows" && scope.Mode == "read-only" && strings.TrimSpace(command) == "pwd" {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		path := filepath.ToSlash(scope.Workdir)
		if len(path) >= 3 && path[1] == ':' && path[2] == '/' {
			path = "/" + strings.ToLower(path[:1]) + path[2:]
		}
		_, err := fmt.Fprintln(output, path)
		return 0, err
	}
	return executeDSHCommand(ctx, scope, "bash", program, command, output, output, nil)
}
