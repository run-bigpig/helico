package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/attachments"
	"helico/internal/protocol"
)

type delegationToolTarget struct {
	ProfileID     *string `json:"profileId"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Agent         string  `json:"agent"`
	Capability    *string `json:"capability"`
	ReadOnly      bool    `json:"readOnly"`
	ModelProvider *string `json:"modelProvider"`
	Quota         struct {
		State  string
		Stale  bool
		Window *struct {
			Kind        string
			Model       *string
			UsedPercent float64
			ResetsAt    *int64
		}
	}
}

type delegationToolModel struct {
	ID      string   `json:"id"`
	Label   *string  `json:"label"`
	Default bool     `json:"default,omitempty"`
	Efforts []string `json:"efforts,omitempty"`
}

func registerAgentDelegationTools(server *sdk.Server, options BuiltinOptions) {
	text := func(minimum, maximum int) map[string]any {
		return map[string]any{"type": "string", "minLength": minimum, "maxLength": maximum}
	}
	id := map[string]string{"type": "string", "format": "uuid"}
	withCall := toolSchema(map[string]any{"callId": id}, "callId")
	for _, tool := range []struct {
		name, method, description string
		readOnly                  bool
		schema                    map[string]any
	}{
		{"list", "agentCalls.targets", "查找当前会话可委派的智能体、模型、effort 和配额。带 id 的是用户配置，直接调用则使用 agent。", true, toolSchema(map[string]any{})},
		{"dispatch", "agentCalls.dispatch", "派发一个子任务。profileId 和 agent 选一个。提供目标、必要背景、文件范围和交付要求。重试沿用 ref。shared 开发委派等待当前回合结束，worktree 委派从唯一可写项目的干净提交创建独立分支。结果自动送回。", false, toolSchema(map[string]any{
			"profileId": id, "agent": text(1, 40), "model": text(1, 200), "effort": text(1, 200),
			"capability":  map[string]any{"type": "string", "enum": []string{"readOnly", "develop"}},
			"workspace":   map[string]any{"type": "string", "enum": []string{"shared", "worktree"}},
			"instruction": text(1, 20000), "ref": text(1, 200),
		}, "instruction", "ref")},
		{"status", "agentCalls.list", "查看当前会话的委派记录、状态和结果。通过本工具读到的结果会标记为已送达。", true, toolSchema(map[string]any{})},
		{"cancel", "agentCalls.cancel", "取消当前会话的一项委派，保留工作记录和文件。", false, withCall},
		{"resume", "agentCalls.resume", "让失败或取消的共享目录委派在原子会话继续。任务有变化时重新委派。", false, withCall},
	} {
		server.AddTool(&sdk.Tool{
			Name: "helico_agent_" + tool.name, Description: tool.description, InputSchema: tool.schema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: tool.readOnly, IdempotentHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)},
		}, serveAgentDelegationTool(options, tool.method))
	}
}

func registerSquadCallTools(server *sdk.Server, options BuiltinOptions) {
	id := map[string]string{"type": "string", "format": "uuid"}
	for _, tool := range []struct {
		name, method, description string
		readOnly                  bool
		schema                    map[string]any
	}{
		{"list", "squadCalls.targets", "查看当前会话可以调用的团队、成员、权限和额度。用户 @团队时先查找团队，再用 helico_team_dispatch 委派。", true, toolSchema(map[string]any{})},
		{"dispatch", "squadCalls.dispatch", "从当前会话的干净 Git 提交创建独立团队任务，沿用当前权限。提供目标、背景、工作范围和验收标准。保留 ref 以便重试。派出后结束当前回合，结果会自动返回。", false, toolSchema(map[string]any{
			"squadId": id, "instruction": map[string]any{"type": "string", "minLength": 1, "maxLength": 20000},
			"ref":    map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
			"images": map[string]any{"type": "array", "maxItems": 20, "items": map[string]string{"type": "string", "pattern": attachments.ID.String()}},
		}, "squadId", "instruction", "ref")},
		{"status", "squadCalls.list", "查看当前会话的团队委派和最新结果。读取结果后会标记为已送达。", true, toolSchema(map[string]any{})},
		{"cancel", "squadCalls.cancel", "停止本会话的一项团队委派，保留任务、分支和文件。", false, toolSchema(map[string]any{"callId": id}, "callId")},
	} {
		server.AddTool(&sdk.Tool{
			Name: "helico_team_" + tool.name, Description: tool.description, InputSchema: tool.schema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: tool.readOnly, IdempotentHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)},
		}, serveAgentDelegationTool(options, tool.method))
	}
}

func serveAgentDelegationTool(options BuiltinOptions, method string) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		if method == "agentCalls.targets" {
			targets, err := listDelegationToolTargets(ctx, options)
			if err != nil {
				return toolText(err.Error(), true), nil
			}
			return toolText(string(targets), false), nil
		}
		params := make(map[string]json.RawMessage)
		if len(request.Params.Arguments) != 0 {
			if err := json.Unmarshal(request.Params.Arguments, &params); err != nil || params == nil {
				return toolText("需要对象参数", true), nil
			}
		}
		if method == "agentCalls.dispatch" && params["ref"] == nil {
			return toolText("委派需要 ref，重试时沿用原值", true), nil
		}
		params["id"], _ = json.Marshal(options.Conversation)
		if method == "agentCalls.list" || method == "squadCalls.list" {
			params["read"] = json.RawMessage("true")
		}
		var result json.RawMessage
		if err := builtinCoreCall(ctx, options.Home, method, params, &result); err != nil {
			var rpcErr *protocol.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Data != nil && rpcErr.Data.Reason == "project-config-untrusted" {
				return toolText("项目的 setup 命令尚未确认，请用户先在项目设置中确认："+rpcErr.Message, true), nil
			}
			return toolText(err.Error(), true), nil
		}
		return toolText(string(result), false), nil
	}
}

func listDelegationToolTargets(ctx context.Context, options BuiltinOptions) (json.RawMessage, error) {
	var targets []delegationToolTarget
	if err := builtinCoreCall(ctx, options.Home, "agentCalls.targets", map[string]string{"id": options.Conversation}, &targets); err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, len(targets))
	for _, target := range targets {
		quota := map[string]any{"state": target.Quota.State}
		if w := target.Quota.Window; w != nil {
			quota["window"], quota["usedPercent"] = w.Kind, math.Round(w.UsedPercent)
			if w.Model != nil {
				quota["model"] = *w.Model
			}
			if w.ResetsAt != nil {
				quota["resetsAt"] = time.UnixMilli(*w.ResetsAt).Format("2006/01/02 15:04:05")
			}
		}
		if target.Quota.Stale {
			quota["stale"] = true
		}
		row := map[string]any{"name": target.Name, "agent": target.Agent, "quota": quota}
		if target.ProfileID != nil {
			row["id"], row["description"], row["capability"] = *target.ProfileID, target.Description, target.Capability
		} else {
			row["readOnly"] = target.ReadOnly
			row["models"] = delegationToolModels(ctx, options.Home, target)
		}
		result = append(result, row)
	}
	return json.Marshal(result)
}

func delegationToolModels(ctx context.Context, home string, target delegationToolTarget) []delegationToolModel {
	params := map[string]string{"agent": target.Agent}
	if target.ModelProvider != nil {
		params["modelProvider"] = *target.ModelProvider
	}
	var catalog struct {
		Models []struct {
			delegationToolModel
			IsDefault bool `json:"isDefault"`
		}
	}
	if err := builtinCoreCall(ctx, home, "conversations.chatCatalog", params, &catalog); err != nil {
		return nil
	}
	var models []delegationToolModel
	for _, model := range catalog.Models {
		model.Default = model.IsDefault
		models = append(models, model.delegationToolModel)
	}
	return models
}
