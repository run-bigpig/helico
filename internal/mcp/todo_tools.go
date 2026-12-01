package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"helico/internal/protocol"
	"helico/internal/store"
)

func registerTodoTools(server *sdk.Server, options BuiltinOptions) {
	text := map[string]string{"type": "string"}
	owner := map[string]any{"type": "string", "enum": []string{"user", "agent"}}
	for _, spec := range []struct {
		action      string
		title       string
		description string
		schema      map[string]any
	}{
		{"list", "查看待办", "列出这条会话的待办组、每项的负责人和完成状态，返回供其他待办工具使用的 id。", toolSchema(map[string]any{})},
		{"add", "记下待办", "把用户以后需要处理或可以交给 Agent 的事记在这条会话的待办里。同名未完成组会合并，已有的项目会跳过。组标题概括用途，每项写清要做的事。owner 默认为 user，可指定 agent。", toolSchema(map[string]any{
			"title": text, "note": text, "group": text,
			"items": map[string]any{"type": "array", "minItems": 1, "maxItems": store.MaxTodoItems,
				"items": map[string]any{"anyOf": []any{text, toolSchema(map[string]any{"text": text, "owner": owner}, "text")}}},
		}, "title", "items")},
		{"check", "勾掉待办", "标记一项或一组待办已完成。省略 item 时处理整组，done 为 false 时恢复为未完成。", toolSchema(map[string]any{
			"group": text, "item": text, "done": map[string]string{"type": "boolean"},
		}, "group")},
	} {
		server.AddTool(&sdk.Tool{
			Name: "user_todo_" + spec.action, Title: spec.title, Description: spec.description, InputSchema: spec.schema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: spec.action == "list", IdempotentHint: spec.action != "add", DestructiveHint: new(false)},
		}, serveTodoTool(options, spec.action))
	}
}

func serveTodoTool(options BuiltinOptions, action string) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		params, ok := todoParams(action, options.Conversation, request.Params.Arguments)
		if !ok {
			return toolText("参数不对：请检查待办标题、内容和 id。", true), nil
		}
		var settings struct{ UserTodos *bool }
		err := builtinCoreCall(ctx, options.Home, "system.chatSettings", struct{}{}, &settings)
		if err != nil {
			return toolText("没能完成："+err.Error(), true), nil
		}
		if settings.UserTodos != nil && !*settings.UserTodos {
			return toolText("用户已在设置里关闭了待办：不要再查看、记录或勾选待办，要用户之后做的事在回复里说明即可。", true), nil
		}
		var groups []store.TodoGroup
		if err := builtinCoreCall(ctx, options.Home, "todos."+action, params, &groups); err != nil {
			return toolText("没能完成："+err.Error(), true), nil
		}
		result := todosText(groups)
		if action == "add" {
			result = "已记成待办，用户在检查器的「待办」里能看到。\n\n" + result
		}
		return toolText(result, false), nil
	}
}

func todoParams(action, id string, raw json.RawMessage) (map[string]any, bool) {
	params := map[string]any{"id": id}
	var args map[string]json.RawMessage
	if len(raw) != 0 && (json.Unmarshal(raw, &args) != nil || args == nil) {
		return nil, false
	}
	if action == "list" {
		return params, true
	}
	var input struct {
		Title string
		Items []json.RawMessage
	}
	if len(raw) == 0 || json.Unmarshal(raw, &input) != nil {
		return nil, false
	}
	for _, field := range []struct{ name, key string }{{"group", "groupId"}, {"item", "itemId"}, {"note", "note"}} {
		value, ok := args[field.name]
		if !ok {
			continue
		}
		var text *string
		if json.Unmarshal(value, &text) != nil || text == nil {
			return nil, false
		}
		trimmed := strings.TrimSpace(*text)
		if trimmed == "" && field.name != "note" {
			return nil, false
		}
		params[field.key] = trimmed
	}
	if action == "check" {
		if _, ok := params["groupId"]; !ok {
			return nil, false
		}
		done := true
		if value, ok := args["done"]; ok {
			var supplied *bool
			if json.Unmarshal(value, &supplied) != nil || supplied == nil {
				return nil, false
			}
			done = *supplied
		}
		params["done"] = done
		return params, true
	}
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" || protocol.ClipText(input.Title, 120) != input.Title || len(input.Items) == 0 || len(input.Items) > store.MaxTodoItems {
		return nil, false
	}
	items := make([]any, 0, len(input.Items))
	for _, raw := range input.Items {
		var item string
		if json.Unmarshal(raw, &item) == nil && item != "" {
			items = append(items, map[string]string{"text": item})
		} else {
			items = append(items, raw)
		}
	}
	params["title"], params["items"] = input.Title, items
	return params, true
}

func todosText(groups []store.TodoGroup) string {
	if len(groups) == 0 {
		return "这条会话还没有待办。"
	}
	var open int
	var content strings.Builder
	for _, group := range groups {
		title := group.Title
		if group.Note != nil && *group.Note != "" {
			title += " · " + *group.Note
		}
		fmt.Fprintf(&content, "\n\n## %s（组 id %s）", title, group.ID)
		for _, item := range group.Items {
			box, owner := " ", "要用户做"
			if item.Done {
				box = "x"
			} else {
				open++
			}
			if item.Owner == "agent" {
				owner = "Agent 可做"
			}
			fmt.Fprintf(&content, "\n- [%s] %s · %s（id %s）", box, item.Text, owner, item.ID)
		}
	}
	return fmt.Sprintf("共 %d 组，%d 项未完成：%s", len(groups), open, content.String())
}
