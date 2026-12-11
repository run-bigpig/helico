package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"helico/internal/attachments"
	"helico/internal/backend"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type BuiltinOptions struct {
	Home         string
	Conversation string
	DSHStage     string
	PiStage      string
	DSHWrite     bool
	PlanOnly     bool
	History      bool
	NoTodos      bool
	ReadyFile    string
	ReadyOnList  bool
}

func RunBuiltin(ctx context.Context, options BuiltinOptions) error {
	var conversation struct {
		TaskID               *string `json:"taskId"`
		DiscussionID         *string `json:"discussionId"`
		ParentConversationID *string `json:"parentConversationId"`
		ChatOptions          struct {
			PermissionMode string `json:"permissionMode"`
		} `json:"chatOptions"`
		WorkspaceReadOnly bool            `json:"workspaceReadOnly"`
		PlanOnly          bool            `json:"planOnly"`
		SquadRunID        *string         `json:"squadRunId"`
		RoutineID         *string         `json:"routineId"`
		HelperOf          *string         `json:"helperOf"`
		ArchivedAt        *int64          `json:"archivedAt"`
		Channel           json.RawMessage `json:"channel"`
	}
	if options.Conversation != "" {
		if err := builtinCoreCall(ctx, options.Home, "conversations.get", map[string]string{"id": options.Conversation}, &conversation); err != nil {
			return err
		}
		options.PlanOnly = options.PlanOnly || conversation.PlanOnly || conversation.WorkspaceReadOnly ||
			conversation.DiscussionID != nil && (conversation.ChatOptions.PermissionMode == "plan" || conversation.ChatOptions.PermissionMode == "readOnly")
		options.NoTodos = options.NoTodos || conversation.DiscussionID != nil || conversation.ParentConversationID != nil || conversation.SquadRunID != nil
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "helico", Version: "0.0.0"}, &sdk.ServerOptions{Capabilities: &sdk.ServerCapabilities{}})
	addBuiltinReadiness(server, options)
	if options.PiStage != "" {
		registerPiTools(server, options)
	}
	server.AddTool(previewTool(), servePreview(attachments.New(options.Home)))
	if options.Conversation != "" {
		registerBrowserTools(server, options)
		registerTerminalTools(server, options)
		registerPullRequestTools(server, options, conversation.TaskID)
		if conversation.TaskID != nil {
			registerPluginTools(ctx, server, options)
		}
		if conversation.SquadRunID != nil || conversation.TaskID != nil && conversation.WorkspaceReadOnly && !conversation.PlanOnly {
			registerSquadTools(ctx, server, options)
		}
		if conversation.DiscussionID == nil && conversation.ParentConversationID == nil && conversation.SquadRunID == nil &&
			conversation.RoutineID == nil && conversation.HelperOf == nil && conversation.ArchivedAt == nil &&
			(len(conversation.Channel) == 0 || string(conversation.Channel) == "null") {
			allowed := true
			if conversation.TaskID != nil {
				var task struct{ SquadID *string }
				err := builtinCoreCall(ctx, options.Home, "tasks.get", map[string]string{"id": *conversation.TaskID}, &task)
				allowed = err == nil && task.SquadID == nil
			}
			if allowed {
				registerAgentDelegationTools(server, options)
				registerSquadCallTools(server, options)
			}
		}
		if !options.NoTodos {
			registerTodoTools(server, options)
		}
	}
	if options.History {
		registerHistoryTools(server, options)
	}
	return server.Run(ctx, &sdk.StdioTransport{MaxLineLength: maxMessage})
}

func addBuiltinReadiness(server *sdk.Server, options BuiltinOptions) {
	if options.ReadyFile != "" {
		server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
			return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
				result, err := next(ctx, method, request)
				ready := method == "initialize" || method == "server/discover"
				if options.ReadyOnList {
					ready = method == "tools/list"
				}
				if err == nil && ready {
					err = privatejson.Write(options.ReadyFile, map[string]bool{"ready": true})
				}
				return result, err
			}
		})
	}
}

func builtinCoreCall(ctx context.Context, home, method string, params, output any) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	conn, err := dialBuiltinCore(ctx, home)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	return callBuiltinCore(ctx, conn, 1, method, params, output)
}

func dialBuiltinCore(ctx context.Context, home string) (*websocket.Conn, error) {
	endpoint, err := backend.ReadEndpoint(home)
	if err != nil || endpoint.Product != "helico" {
		return nil, errors.New("helico core 没有运行")
	}
	conn, _, err := websocket.Dial(ctx, endpoint.URL(), nil)
	if err != nil {
		return nil, errors.New("连接不到 helico core")
	}
	conn.SetReadLimit(maxMessage)
	return conn, nil
}

func scopedBuiltinCoreCall(ctx context.Context, options BuiltinOptions, kind, method string, fields, result any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	conn, err := dialBuiltinCore(ctx, options.Home)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	var hello struct{ ProtocolVersion int }
	err = callBuiltinCore(ctx, conn, 1, "system.hello", map[string]any{
		"protocolVersion": protocol.Version,
		"client":          map[string]string{"kind": kind, "conversationId": options.Conversation},
	}, &hello)
	if err != nil {
		return err
	}
	if hello.ProtocolVersion != protocol.Version {
		return errors.New("helico core 协议版本不匹配")
	}
	return callBuiltinCore(ctx, conn, 2, method, fields, result)
}

func callBuiltinCore(ctx context.Context, conn *websocket.Conn, id int, method string, params, output any) error {
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, request); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var response struct {
			ID     int                `json:"id"`
			Result json.RawMessage    `json:"result"`
			Error  *protocol.RPCError `json:"error"`
		}
		if json.Unmarshal(data, &response) != nil || response.ID != id {
			continue
		}
		if response.Error != nil {
			return response.Error
		}
		return json.Unmarshal(response.Result, output)
	}
}

func toolText(text string, failed bool) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}, IsError: failed}
}

func toolSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func previewTool() *sdk.Tool {
	text := map[string]string{"type": "string"}
	return &sdk.Tool{Name: "show_preview", Title: "在对话里展示网页或图片",
		Description: "用绝对路径在对话里展示 HTML、SVG 或图片。使用 path 展示一个文件，或用 files 展示一组文件。",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema: toolSchema(map[string]any{
			"path": text, "title": text,
			"layout": map[string]any{"type": "string", "enum": []string{"compare", "tabs", "grid"}},
			"files": map[string]any{"type": "array", "minItems": 1, "maxItems": 24,
				"items": toolSchema(map[string]any{"path": text, "title": text}, "path")},
		})}
}

func servePreview(images *attachments.Store) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			Path   *string
			Layout string
			Files  []struct{ Path string }
		}
		if json.Unmarshal(request.Params.Arguments, &input) != nil || (input.Path == nil) == (input.Files == nil) ||
			len(input.Files) > 24 || input.Files != nil && len(input.Files) == 0 ||
			input.Layout != "" && !slices.Contains([]string{"compare", "tabs", "grid"}, input.Layout) {
			return toolText("path 和 files 二选一。files 是 1–24 个文件。", true), nil
		}
		paths := make([]string, 0, len(input.Files)+1)
		if input.Path != nil {
			paths = append(paths, strings.TrimSpace(*input.Path))
		}
		for _, file := range input.Files {
			paths = append(paths, strings.TrimSpace(file.Path))
		}
		kinds := make([]bool, 0, len(paths))
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			isImage, err := previewFile(path)
			if err != nil {
				return toolText("没能展示："+err.Error(), true), nil
			}
			kinds = append(kinds, isImage)
		}
		text := "已在对话里展示给用户。用户会在这一条下面看到页面。"
		if len(paths) == 1 && kinds[0] {
			text = "已在对话里展示给用户。用户会在这一条下面看到这张图片。"
		} else if len(paths) > 1 {
			text = fmt.Sprintf("已在对话里展示给用户：%d 个文件。用户会在这一条下面看到它们。", len(paths))
		}
		lines := []string{text}
		for index, path := range paths {
			if kinds[index] {
				if marker := previewImageMarker(ctx, images, path); marker != "" {
					lines = append(lines, marker)
				}
			}
		}
		return toolText(strings.Join(lines, "\n"), false), nil
	}
}

func previewFile(path string) (bool, error) {
	if !filepath.IsAbs(path) {
		return false, errors.New("要用绝对路径")
	}
	var image bool
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		image = true
	case ".html", ".htm", ".svg":
	default:
		return false, errors.New("只能展示 .html、.htm、.svg，或 .png、.jpg、.jpeg、.gif、.webp 图片")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false, fmt.Errorf("文件不存在：%s", path)
	}
	return image, nil
}

func previewImageMarker(ctx context.Context, images *attachments.Store, path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, attachments.MaxBytes+1))
	if err != nil {
		return ""
	}
	info, err := images.Put(ctx, data, false)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("[helico-image %s %dx%d]", info.ID, info.Width, info.Height)
}
