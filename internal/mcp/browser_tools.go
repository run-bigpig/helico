package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"helico/internal/attachments"
)

type coreBrowserTab struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

type coreBrowserPage struct {
	Outcome  string           `json:"outcome"`
	Tab      coreBrowserTab   `json:"tab"`
	Snapshot string           `json:"snapshot"`
	Image    attachments.Info `json:"image"`
}

type browserTools struct {
	options BuiltinOptions
	mu      sync.Mutex
	current string
}

func registerBrowserTools(server *sdk.Server, options BuiltinOptions) {
	browser := &browserTools{options: options}
	text := map[string]string{"type": "string"}
	integer := map[string]string{"type": "integer"}
	boolean := map[string]string{"type": "boolean"}
	stringsSchema := map[string]any{"type": "array", "items": text}
	viewport := toolSchema(map[string]any{"width": integer, "height": integer}, "width", "height")
	for _, entry := range []struct {
		kind, title, description string
		readOnly                 bool
		fields                   map[string]any
		required                 []string
	}{
		{"navigate", "打开页面", "打开 URL，或在标签页中后退、前进、刷新。首次访问外部站点可能需要用户确认。", false,
			map[string]any{"url": text, "history": map[string]any{"type": "string", "enum": []string{"back", "forward", "reload"}}, "viewport": viewport}, nil},
		{"snapshot", "读取页面快照", "读当前页面的无障碍树和元素引用。", true, map[string]any{}, nil},
		{"screenshot", "截图", "截取标签页、整页或指定元素并返回图片。", true, map[string]any{"fullPage": boolean, "ref": text}, nil},
		{"click", "点击", "点击页面快照中的元素。", false, map[string]any{"ref": text, "button": text, "double": boolean, "modifiers": stringsSchema}, []string{"ref"}},
		{"type", "输入文字", "在页面快照中的输入框或编辑区输入文字。", false, map[string]any{"ref": text, "text": text, "replace": boolean, "submit": boolean}, []string{"ref", "text"}},
		{"press", "按键", "在页面上按一个键，例如 Enter 或 Control+a。", false, map[string]any{"key": text}, []string{"key"}},
		{"hover", "悬停", "将鼠标移到快照中的元素上。", false, map[string]any{"ref": text}, []string{"ref"}},
		{"scroll", "滚动", "沿指定方向滚动页面或可滚动元素。", true, map[string]any{"direction": text, "amount": integer, "ref": text}, []string{"direction"}},
		{"select", "选择下拉项", "按值或显示文字选择下拉项。", false, map[string]any{"ref": text, "values": stringsSchema}, []string{"ref", "values"}},
		{"wait", "等待", "等文字出现、消失，或等指定秒数。", true, map[string]any{"text": text, "textGone": text, "seconds": map[string]string{"type": "number"}}, nil},
		{"tabs", "标签页", "列出、新开、切换或关闭本会话的标签页。", false,
			map[string]any{"action": map[string]any{"type": "string", "enum": []string{"list", "new", "switch", "close"}}, "url": text, "viewport": viewport}, nil},
		{"console", "读取诊断", "读取控制台、页面错误和网络诊断。", true, map[string]any{"sinceNavigation": boolean, "requestId": text}, nil},
		{"upload", "上传文件", "将本后台可读的绝对路径文件上传到指定的文件输入元素。", false, map[string]any{"ref": text, "files": stringsSchema}, []string{"ref", "files"}},
		{"downloads", "查看下载", "列出本会话的浏览器下载。", true, map[string]any{}, nil},
	} {
		if options.PlanOnly && !entry.readOnly {
			continue
		}
		entry.fields["tabId"] = text
		handler := func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			args := decodeMessage(request.Params.Arguments)
			if len(request.Params.Arguments) == 0 {
				args = make(message)
			}
			if args == nil {
				return toolText("参数必须是对象。", true), nil
			}
			result, err := browser.call(ctx, entry.kind, args)
			if err != nil {
				return toolText("浏览器操作失败："+err.Error(), true), nil
			}
			return result, nil
		}
		if !entry.readOnly {
			handler = guardDSHBuiltinTool(options, handler)
		}
		server.AddTool(&sdk.Tool{Name: "browser_" + entry.kind, Title: entry.title, Description: entry.description,
			InputSchema: toolSchema(entry.fields, entry.required...), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: entry.readOnly, IdempotentHint: entry.readOnly}}, handler)
	}
	server.AddTool(&sdk.Tool{Name: "browser_bookmarks", Title: "查找收藏", Description: "按标题、地址或文件夹找收藏。",
		InputSchema: toolSchema(map[string]any{"query": text, "limit": integer}), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}},
		serveBookmarks(options.Home))
}

func (tools *browserTools) call(ctx context.Context, kind string, args message) (*sdk.CallToolResult, error) {
	// Always bind the user's selected conversation even if an agent supplies extra fields.
	args["conversationId"], _ = json.Marshal(tools.options.Conversation)
	if kind == "downloads" {
		var records []json.RawMessage
		if err := tools.rpc(ctx, kind, args, &records); err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return toolText("这个会话还没有下载文件。", false), nil
		}
		data, err := json.MarshalIndent(records, "", "  ")
		return toolText(string(data), false), err
	}
	if kind == "tabs" {
		return tools.tabs(ctx, args)
	}
	if kind == "navigate" {
		return tools.navigate(ctx, args)
	}
	if err := tools.tabParams(ctx, args); err != nil {
		return nil, err
	}
	if kind == "console" {
		var data json.RawMessage
		if err := tools.rpc(ctx, kind, args, &data); err != nil {
			return nil, err
		}
		return toolText(string(data), false), nil
	}
	var page coreBrowserPage
	if err := tools.rpc(ctx, kind, args, &page); err != nil {
		return nil, err
	}
	if kind == "screenshot" {
		result := toolText("截图已保存。\n"+formatBrowserPage(page), false)
		if attachments.ID.MatchString(page.Image.ID) && page.Image.Size <= attachments.MaxBytes {
			if data, err := os.ReadFile(filepath.Join(tools.options.Home, "attachments", page.Image.ID)); err == nil && len(data) <= attachments.MaxBytes {
				result.Content = append([]sdk.Content{&sdk.ImageContent{Data: data, MIMEType: page.Image.MIME}}, result.Content...)
			}
		}
		return result, nil
	}
	return toolText(formatBrowserPage(page), false), nil
}

func (tools *browserTools) rpc(ctx context.Context, kind string, args message, output any) error {
	return builtinCoreCall(ctx, tools.options.Home, "browser."+kind, args, output)
}

func (tools *browserTools) tabList(ctx context.Context, args message) ([]coreBrowserTab, error) {
	var tabs []coreBrowserTab
	err := tools.rpc(ctx, "tabs", message{"conversationId": args["conversationId"]}, &tabs)
	return tabs, err
}

func (tools *browserTools) selectTab(id string) {
	tools.mu.Lock()
	tools.current = id
	tools.mu.Unlock()
}

func (tools *browserTools) currentTab() string {
	tools.mu.Lock()
	defer tools.mu.Unlock()
	return tools.current
}

func (tools *browserTools) tabParams(ctx context.Context, args message) error {
	id := args.text("tabId")
	if id == "" {
		tabs, err := tools.tabList(ctx, args)
		if err != nil {
			return err
		}
		id = chooseBrowserTab(tabs, tools.currentTab())
	}
	if id == "" {
		return errors.New("没有打开的标签页，先用 browser_navigate 打开一个页面")
	}
	tools.selectTab(id)
	args["tabId"], _ = json.Marshal(id)
	return nil
}

func chooseBrowserTab(tabs []coreBrowserTab, current string) string {
	if len(tabs) == 0 {
		return ""
	}
	active := tabs[len(tabs)-1].ID
	for _, tab := range tabs {
		if tab.ID == current {
			return current
		}
		if tab.Active {
			active = tab.ID
		}
	}
	return active
}

func (tools *browserTools) navigate(ctx context.Context, args message) (*sdk.CallToolResult, error) {
	address, history := args.text("url"), args.text("history")
	if (address == "") == (history == "") || (history != "" && history != "back" && history != "forward" && history != "reload") {
		return nil, errors.New("url 和 history 二选一")
	}
	if args.text("tabId") == "" && address != "" {
		tabs, err := tools.tabList(ctx, args)
		if err != nil {
			return nil, err
		}
		if len(tabs) == 0 {
			return tools.openTab(ctx, args)
		}
	}
	if err := tools.tabParams(ctx, args); err != nil {
		return nil, err
	}
	to := map[string]string{"url": address}
	if history != "" {
		to = map[string]string{"history": history}
	}
	args["to"], _ = json.Marshal(to)
	var page coreBrowserPage
	if err := tools.rpc(ctx, "navigate", args, &page); err != nil {
		return nil, err
	}
	return navigationResult(page), nil
}

func (tools *browserTools) openTab(ctx context.Context, args message) (*sdk.CallToolResult, error) {
	var page coreBrowserPage
	if err := tools.rpc(ctx, "open", args, &page); err != nil {
		return nil, err
	}
	tools.selectTab(page.Tab.ID)
	return navigationResult(page), nil
}

func (tools *browserTools) tabs(ctx context.Context, args message) (*sdk.CallToolResult, error) {
	action := args.text("action")
	if action == "new" {
		return tools.openTab(ctx, args)
	}
	tabs, err := tools.tabList(ctx, args)
	if err != nil {
		return nil, err
	}
	id := args.text("tabId")
	current := tools.currentTab()
	if action == "switch" || action == "close" {
		for _, tab := range tabs {
			if tab.ID != id {
				continue
			}
			if action == "switch" {
				tools.selectTab(id)
				return toolText("当前标签页："+formatBrowserPage(coreBrowserPage{Tab: tab}), false), nil
			}
			var result json.RawMessage
			if err := tools.rpc(ctx, "close", args, &result); err != nil {
				return nil, err
			}
			if id == current {
				tools.selectTab("")
			}
			return toolText("已关闭标签页 "+id, false), nil
		}
		return nil, errors.New("标签页不存在，先用 browser_tabs 看一下有哪些")
	}
	if action != "" && action != "list" {
		return nil, errors.New("不支持的标签页操作")
	}
	if len(tabs) == 0 {
		return toolText("这个会话还没有打开标签页。", false), nil
	}
	lines := make([]string, 0, len(tabs))
	for _, tab := range tabs {
		marker := ""
		if tab.ID == current {
			marker = "（当前）"
		}
		lines = append(lines, fmt.Sprintf("- %s%s %s %s", tab.ID, marker, tab.Title, tab.URL))
	}
	return toolText(strings.Join(lines, "\n"), false), nil
}

func formatBrowserPage(page coreBrowserPage) string {
	text := fmt.Sprintf("标签页：%s\n标题：%s\n网址：%s", page.Tab.ID, page.Tab.Title, page.Tab.URL)
	if page.Snapshot != "" {
		text += "\n\n" + page.Snapshot
	}
	return text
}

func navigationResult(page coreBrowserPage) *sdk.CallToolResult {
	switch page.Outcome {
	case "awaiting-host":
		return toolText("等待用户确认：已在对话里请用户允许访问该站点。等用户同意后再调用 browser_navigate。", false)
	case "denied":
		return toolText("用户拒绝了访问该站点。", true)
	default:
		return toolText(formatBrowserPage(page), false)
	}
}

func serveBookmarks(home string) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			Query string
			Limit int
		}
		if len(request.Params.Arguments) > 0 && json.Unmarshal(request.Params.Arguments, &input) != nil || input.Limit < 0 || input.Limit > 200 {
			return toolText("参数不对。", true), nil
		}
		if input.Limit == 0 {
			input.Limit = 50
		}
		var bookmarks []struct{ Title, URL, Folder string }
		if err := builtinCoreCall(ctx, home, "bookmarks.list", struct{}{}, &bookmarks); err != nil {
			return toolText("没能读取收藏："+err.Error(), true), nil
		}
		words := strings.Fields(strings.ToLower(input.Query))
		lines := []string{}
		for _, bookmark := range bookmarks {
			label := strings.ToLower(strings.Join([]string{bookmark.Title, bookmark.URL, bookmark.Folder}, " "))
			matched := true
			for _, word := range words {
				matched = matched && strings.Contains(label, word)
			}
			if matched {
				lines = append(lines, fmt.Sprintf("- %s %s %s", bookmark.Title, bookmark.URL, bookmark.Folder))
			}
		}
		if len(lines) == 0 {
			return toolText("收藏里没有匹配的网页。", false), nil
		}
		return toolText(strings.Join(lines[:min(len(lines), input.Limit)], "\n"), false), nil
	}
}
