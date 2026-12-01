package mcp

import (
	"context"
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerSquadTools(ctx context.Context, server *sdk.Server, options BuiltinOptions) {
	var run *struct{ LeaderConversationID *string }
	err := builtinCoreCall(ctx, options.Home, "squads.roster", map[string]string{"id": options.Conversation}, &run)
	if err != nil || run == nil {
		return
	}
	leader := run.LeaderConversationID != nil && *run.LeaderConversationID == options.Conversation
	id := map[string]string{"type": "string", "format": "uuid"}
	text := map[string]any{"type": "string", "minLength": 1, "maxLength": 20000}
	for _, tool := range []struct {
		name, description string
		schema            map[string]any
	}{
		{"roster", "查看当前任务的团队成员、职责、工作指令和结果。", toolSchema(map[string]any{})},
		{"dispatch", "为团队派活并返回工作 ID。结束回合后，成员结果会自动送回。retryOf 可以替换一次失败或取消的工作。", toolSchema(map[string]any{
			"memberId": id, "instruction": text, "capability": map[string]any{"type": "string", "enum": []string{"readOnly", "develop"}}, "retryOf": id,
		}, "memberId", "instruction", "capability")},
		{"finish", "队长提交整体成果及验证摘要。完成所有工作且当前回合成功结束后，任务进入待验收。", toolSchema(map[string]any{"summary": text}, "summary")},
	} {
		readOnly := tool.name == "roster"
		if !readOnly && !leader {
			continue
		}
		server.AddTool(&sdk.Tool{Name: "helico_squad_" + tool.name, Description: tool.description, InputSchema: tool.schema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly, IdempotentHint: readOnly, DestructiveHint: new(false), OpenWorldHint: new(false)}},
			func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				params := map[string]json.RawMessage{}
				if len(request.Params.Arguments) != 0 && (json.Unmarshal(request.Params.Arguments, &params) != nil || params == nil) {
					return toolText("需要对象参数", true), nil
				}
				params["id"], _ = json.Marshal(options.Conversation)
				var result json.RawMessage
				if err := builtinCoreCall(ctx, options.Home, "squads."+tool.name, params, &result); err != nil {
					return toolText(err.Error(), true), nil
				}
				return toolText(string(result), false), nil
			})
	}
}
