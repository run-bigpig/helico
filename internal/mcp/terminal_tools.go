package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func registerTerminalTools(server *sdk.Server, options BuiltinOptions) {
	id := map[string]any{"type": "string", "format": "uuid", "description": "terminal_run 返回的标签 id"}
	readonly := &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)}
	acts := &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)}
	server.AddTool(&sdk.Tool{
		Name: "terminal_read", Title: "读终端的输出",
		Description: "读这条会话自己开的终端最近的纯文本输出、运行状态和退出码。",
		InputSchema: toolSchema(map[string]any{"id": id, "tail": map[string]any{"type": "integer", "minimum": 200, "maximum": 50000}}, "id"),
		Annotations: readonly,
	}, terminalToolHandler(options, "read"))
	if options.PlanOnly {
		return
	}
	server.AddTool(&sdk.Tool{
		Name: "terminal_run", Title: "在用户能看到的终端里运行",
		Description: "在 helico 终端面板为这条会话新开标签，用用户的登录 shell 运行开发服务器、watch 或 tail 等持续命令。" +
			"用 terminal_read 读输出，用 terminal_stop 停止并关闭标签。如需用户确认，等同意后用同样的参数调用。",
		InputSchema: toolSchema(map[string]any{
			"command": map[string]any{"type": "string", "minLength": 1, "maxLength": 4000},
			"cwd":     map[string]any{"type": "string", "description": "工作目录的绝对路径，默认使用会话的工作目录"},
		}, "command"),
		Annotations: acts,
	}, guardDSHBuiltinTool(options, terminalToolHandler(options, "run")))
	server.AddTool(&sdk.Tool{
		Name: "terminal_stop", Title: "停止并关闭终端",
		Description: "停止这条会话通过 terminal_run 打开的命令，并关闭相应终端标签。关闭前可用 terminal_read 读取输出。",
		InputSchema: toolSchema(map[string]any{"id": id}, "id"), Annotations: acts,
	}, guardDSHBuiltinTool(options, terminalToolHandler(options, "stop")))
}

func terminalToolHandler(options BuiltinOptions, action string) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var fields map[string]any
		if json.Unmarshal(request.Params.Arguments, &fields) != nil || fields == nil {
			return toolText("参数不对，请提供有效的终端参数。", true), nil
		}
		fields["conversationId"] = options.Conversation
		switch action {
		case "run":
			var result protocol.TerminalRun
			if err := scopedBuiltinCoreCall(ctx, options, "terminal-tools", "terminals.run", fields, &result); err != nil {
				return terminalToolError(err), nil
			}
			switch result.Outcome {
			case "awaiting":
				return toolText("等待用户确认：已在对话里请用户确认这条命令。先停下，等用户同意后再用同样的命令调用一次。", false), nil
			case "denied":
				return toolText("用户没有同意运行这条命令。", true), nil
			case "started":
				if result.Terminal != nil {
					timer := time.NewTimer(1500 * time.Millisecond)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					var output protocol.TerminalOutput
					ref := map[string]string{"conversationId": options.Conversation, "id": result.Terminal.ID}
					if err := scopedBuiltinCoreCall(ctx, options, "terminal-tools", "terminals.read", ref, &output); err != nil {
						return terminalToolError(err), nil
					}
					return toolText(fmt.Sprintf("已在终端面板里为这条会话开了一个标签运行它，用户能看到。\n标签 id：%s\n工作目录：%s\n用 terminal_read 读之后的输出，用 terminal_stop 停止并关闭标签。\n\n%s",
						result.Terminal.ID, result.Terminal.Cwd, describeTerminalOutput(output)), false), nil
				}
			}
			return toolText("helico core 返回了无效的终端结果。", true), nil
		case "read":
			var output protocol.TerminalOutput
			if err := scopedBuiltinCoreCall(ctx, options, "terminal-tools", "terminals.read", fields, &output); err != nil {
				return terminalToolError(err), nil
			}
			return toolText(describeTerminalOutput(output), false), nil
		default:
			fields["close"] = true
			var result struct{ Closed bool }
			if err := scopedBuiltinCoreCall(ctx, options, "terminal-tools", "terminals.stop", fields, &result); err != nil {
				return terminalToolError(err), nil
			}
			if result.Closed {
				return toolText("命令已停止，终端标签已关闭。", false), nil
			}
			return toolText("命令已停止，当前后台版本会保留终端标签。", false), nil
		}
	}
}

func terminalToolError(err error) *sdk.CallToolResult {
	var rejected *protocol.RPCError
	if errors.As(err, &rejected) && rejected.Data != nil && rejected.Data.Reason == "terminal-not-found" {
		return toolText("没有这个终端，或者它不是这条会话开的（也可能用户已经关掉了）。", true)
	}
	return toolText("没能完成："+err.Error(), true)
}

func describeTerminalOutput(output protocol.TerminalOutput) string {
	state := "已结束"
	if output.Running {
		state = "还在运行"
	} else if output.ExitCode != nil {
		state += fmt.Sprintf("，退出码 %d", *output.ExitCode)
	}
	if output.Truncated {
		state += "\n（只保留了最后一部分输出）"
	}
	body := output.Output
	if strings.TrimSpace(body) == "" {
		body = "（还没有输出）"
	}
	return fmt.Sprintf("命令：%s\n状态：%s\n\n%s", output.Command, state, body)
}
