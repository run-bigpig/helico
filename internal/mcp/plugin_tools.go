package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

func registerPluginTools(ctx context.Context, server *sdk.Server, options BuiltinOptions) {
	var tools []struct {
		plugin.Tool
		Version string
	}
	if err := scopedBuiltinCoreCall(ctx, options, "plugin-tools", "pluginTools.list", map[string]any{}, &tools); err != nil {
		return
	}
	for _, tool := range tools {
		readOnly := tool.Access == "read"
		if options.PlanOnly && !readOnly {
			continue
		}
		name := tool.FullName()
		description := tool.Description
		if !readOnly {
			description += " 写入需要当前任务的授权。若返回等待确认，用户同意后用相同的参数再次调用。"
		}
		server.AddTool(&sdk.Tool{
			Name: name, Description: description, InputSchema: tool.InputSchema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: new(!readOnly), OpenWorldHint: new(true)},
		}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var reply struct {
				Outcome string
				Result  *plugin.ToolResult
				Problem *plugin.Problem
			}
			arguments := request.Params.Arguments
			if len(arguments) == 0 {
				arguments = []byte("{}")
			}
			params := map[string]any{"name": name, "version": tool.Version, "arguments": arguments}
			if err := scopedBuiltinCoreCall(ctx, options, "plugin-tools", "pluginTools.call", params, &reply); err != nil {
				return toolText(err.Error(), true), nil
			}
			switch reply.Outcome {
			case "awaiting":
				return toolText("等待用户确认。用户同意后，用同样的参数调用一次。", false), nil
			case "sending":
				return toolText("相同操作正在执行，请稍后查看结果。", false), nil
			case "denied":
				return toolText("用户拒绝了本次写入。", true), nil
			case "succeeded":
				if result := reply.Result; result != nil {
					response := toolText(result.Message, false)
					if len(result.Data) > 0 {
						response.StructuredContent = result.Data
						response.Content = append(response.Content, &sdk.TextContent{Text: string(result.Data)})
					}
					return response, nil
				}
			}
			if reply.Problem != nil {
				return toolText(reply.Problem.Message, true), nil
			}
			return toolText("没有取得来源工具结果。", true), nil
		})
	}
}
