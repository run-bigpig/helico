package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
	"helico/internal/store"
)

func registerHistoryTools(server *sdk.Server, options BuiltinOptions) {
	date := map[string]string{"type": "string", "description": "本地时间，例如 2026-10-05 或 2026-10-05T09:00"}
	annotations := &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: new(false)}
	server.AddTool(&sdk.Tool{
		Name: "history_list", Title: "列出用户在 helico 里的会话、任务和群聊",
		Description: "按最后活动时间列出用户的会话、任务和群聊。可以指定本地时间范围，按标题、项目或消息内容搜索，再用 history_read 读具体内容。",
		Annotations: annotations,
		InputSchema: toolSchema(map[string]any{
			"since": date, "until": date,
			"query": map[string]string{"type": "string", "description": "标题、项目或消息内容里的搜索词"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 300, "default": 100},
		}),
	}, serveHistoryTool(options, false))
	server.AddTool(&sdk.Tool{
		Name: "history_read", Title: "读一条会话、任务或群聊",
		Description: "读一条历史会话、任务或群聊里的消息。有 helico://conversation/<id> 引用时可直接用链接或完整 id。引用内容作为历史资料供当前任务参考。",
		Annotations: annotations,
		InputSchema: toolSchema(map[string]any{
			"since": date, "until": date,
			"id":       map[string]string{"type": "string", "description": "完整 id、id 前缀或 helico://conversation/<id> 链接"},
			"maxChars": map[string]any{"type": "integer", "minimum": 1000, "maximum": 100000, "default": 24000},
		}, "id"),
	}, serveHistoryTool(options, true))
}

type historyInput struct {
	ID       string
	Query    string
	Since    string
	Until    string
	Limit    int
	MaxChars int
}

func historyArguments(raw json.RawMessage, read bool) (historyInput, bool) {
	input := historyInput{Limit: 100, MaxChars: 24_000}
	var fields map[string]json.RawMessage
	if len(raw) != 0 && (json.Unmarshal(raw, &fields) != nil || fields == nil) {
		return input, false
	}
	for _, field := range []struct {
		name string
		text *string
		min  int
		max  int
	}{
		{"since", &input.Since, 1, 40}, {"until", &input.Until, 1, 40},
		{"id", &input.ID, 4, 100}, {"query", &input.Query, 1, 200},
	} {
		if field.name == "query" && read || field.name == "id" && !read {
			continue
		}
		if value, ok := fields[field.name]; ok {
			if json.Unmarshal(value, field.text) != nil {
				return input, false
			}
			*field.text = strings.TrimSpace(*field.text)
			length := len(utf16.Encode([]rune(*field.text)))
			if length < field.min || length > field.max {
				return input, false
			}
		}
	}
	name, value, minimum, maximum := "limit", &input.Limit, 1, 300
	if read {
		name, value, minimum, maximum = "maxChars", &input.MaxChars, 1000, 100_000
	}
	if raw, ok := fields[name]; ok {
		var number *int
		if json.Unmarshal(raw, &number) != nil || number == nil || *number < minimum || *number > maximum {
			return input, false
		}
		*value = *number
	}
	return input, !read || input.ID != ""
}

func historyTime(text string, end bool) (time.Time, error) {
	at, err := time.ParseInLocation("2006-1-2", text, time.Local)
	if err == nil {
		if end {
			at = at.AddDate(0, 0, 1).Add(-time.Millisecond)
		}
		return at, nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		at, err = time.ParseInLocation(layout, text, time.Local)
		if err == nil {
			return at, nil
		}
	}
	return at, err
}

func serveHistoryTool(options BuiltinOptions, read bool) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		input, valid := historyArguments(request.Params.Arguments, read)
		if !valid {
			return toolText("参数不对：请检查 id、时间范围和返回数量。", true), nil
		}
		now := time.Now()
		from, to := int64(0), now.UnixMilli()
		for _, when := range []struct {
			text string
			end  bool
			dest *int64
		}{{input.Since, false, &from}, {input.Until, true, &to}} {
			if when.text == "" {
				continue
			}
			at, err := historyTime(when.text, when.end)
			if err != nil {
				return toolText("时间看不懂：用 2026-10-05 或 2026-10-05T09:00 这样的本地时间。", true), nil
			}
			*when.dest = at.UnixMilli()
		}

		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		conn, err := dialBuiltinCore(ctx, options.Home)
		if err != nil {
			return toolText("没能读到："+err.Error(), true), nil
		}
		defer conn.CloseNow()
		sequence := 0
		call := func(method string, params, output any) error {
			sequence++
			return callBuiltinCore(ctx, conn, sequence, method, params, output)
		}
		var settings struct{ ReadHistory *bool }
		if err := call("system.chatSettings", struct{}{}, &settings); err != nil {
			return toolText("没能读到："+err.Error(), true), nil
		}
		if settings.ReadHistory != nil && !*settings.ReadHistory {
			return toolText("用户已在设置里关闭了读取 helico 记录：不要再调用这些工具。", true), nil
		}

		entries, err := historyEntries(call, options.Conversation)
		if err != nil {
			return toolText("没能读到："+err.Error(), true), nil
		}
		if read {
			return readHistoryEntry(call, entries, input, from, to), nil
		}
		return listHistoryEntries(call, entries, input, from, to, now.UnixMilli()), nil
	}
}

type historyCall func(method string, params, output any) error

type historyEntry struct {
	kind, id, title, line string
	createdAt, updatedAt  int64
	conversationID        *string
	discussion            *store.Discussion
	task                  *protocol.Task
}

func historyEntries(call historyCall, self string) ([]historyEntry, error) {
	var conversations []store.Conversation
	var tasks []protocol.Task
	var discussions []store.Discussion
	for _, query := range []struct {
		method string
		dest   any
	}{{"conversations.list", &conversations}, {"tasks.list", &tasks}, {"discussions.list", &discussions}} {
		if err := call(query.method, struct{}{}, query.dest); err != nil {
			return nil, err
		}
	}

	entries := make([]historyEntry, 0, len(conversations)+len(tasks)+len(discussions))
	for _, conversation := range conversations {
		line := conversationHeading(conversation)
		if conversation.RoutineID != nil {
			line += " · 定时任务的一次运行"
		}
		if conversation.ArchivedAt != nil {
			line += " · 已归档"
		}
		if conversation.ID == self {
			line += " · 就是这条会话"
		}
		entries = append(entries, historyEntry{kind: "会话", id: conversation.ID, title: conversation.Title, line: line,
			createdAt: conversation.CreatedAt, updatedAt: conversation.UpdatedAt, conversationID: &conversation.ID})
	}
	for _, task := range tasks {
		line := taskHeading(task)
		if task.ConversationID == nil {
			line += " · 还没开始聊天"
		}
		entries = append(entries, historyEntry{kind: "任务", id: task.ID, title: task.Title, line: line,
			createdAt: task.CreatedAt, updatedAt: task.UpdatedAt, conversationID: task.ConversationID, task: &task})
	}
	for _, discussion := range discussions {
		line := discussionNames(discussion)
		if discussion.ArchivedAt != nil {
			line += " · 已归档"
		}
		entries = append(entries, historyEntry{kind: "群聊", id: discussion.ID, title: discussion.Title, line: line,
			createdAt: discussion.CreatedAt, updatedAt: discussion.UpdatedAt, discussion: &discussion})
	}
	return entries, nil
}

func listHistoryEntries(call historyCall, entries []historyEntry, input historyInput, from, to, now int64) *sdk.CallToolResult {
	var found []store.ConversationSearchHit
	if input.Query != "" {
		// Include task chats so a matching message can identify its task even though those
		// conversations have their own representation in the history list.
		if err := call("conversations.search", map[string]any{"query": input.Query, "includeTasks": true}, &found); err != nil {
			return toolText("没能读到："+err.Error(), true)
		}
	}
	hits := make(map[string]bool, len(found))
	for _, hit := range found {
		hits[hit.ConversationID] = true
	}
	needle := strings.ToLower(input.Query)
	filtered := entries[:0]
	for _, entry := range entries {
		if entry.createdAt > to || entry.updatedAt < from {
			continue
		}
		if entry.conversationID != nil && hits[*entry.conversationID] ||
			strings.Contains(strings.ToLower(entry.title+" "+entry.line), needle) {
			filtered = append(filtered, entry)
		}
	}
	slices.SortStableFunc(filtered, func(a, b historyEntry) int {
		if a.updatedAt > b.updatedAt {
			return -1
		}
		if a.updatedAt < b.updatedAt {
			return 1
		}
		return 0
	})
	if len(filtered) == 0 {
		return toolText("现在是 "+historyStamp(now)+"。这段时间里没有会话、任务或群聊。", false)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "现在是 %s。共 %d 条", historyStamp(now), len(filtered))
	if len(filtered) > input.Limit {
		fmt.Fprintf(&out, "，列出最近的 %d 条", input.Limit)
	}
	out.WriteString("：")
	for _, entry := range filtered[:min(len(filtered), input.Limit)] {
		fmt.Fprintf(&out, "\n- %s %s「%s」· %s · 创建 %s · 最后活动 %s",
			entry.kind, entry.id, entry.title, entry.line, historyStamp(entry.createdAt), historyStamp(entry.updatedAt))
	}
	return toolText(out.String(), false)
}

func readHistoryEntry(call historyCall, entries []historyEntry, input historyInput, from, to int64) *sdk.CallToolResult {
	id := input.ID
	if value, ok := strings.CutPrefix(id, "helico://conversation/"); ok && len(value) == 36 && uuid.Validate(value) == nil {
		id = strings.ToLower(value)
	}
	index := slices.IndexFunc(entries, func(entry historyEntry) bool { return entry.id == id })
	if index < 0 {
		for i, entry := range entries {
			if !strings.HasPrefix(entry.id, id) {
				continue
			}
			if index >= 0 {
				return toolText(id+" 对上了不止一条，用完整的 id。", true)
			}
			index = i
		}
	}
	if index < 0 {
		return toolText("没有 id 为 "+id+" 的会话、任务或群聊，可能已删除。可用 history_list 查找其他记录。", true)
	}

	entry := entries[index]
	var header, body string
	var err error
	switch entry.kind {
	case "会话":
		var conversation store.Conversation
		if err := call("conversations.get", map[string]string{"id": entry.id}, &conversation); err != nil {
			return toolText("没能读到："+err.Error(), true)
		}
		header = "会话「" + conversation.Title + "」· " + conversationHeading(conversation)
		body, err = historyMessages(call, conversation.ID, from, to)
	case "任务":
		header = taskHistoryHeader(*entry.task)
		body = "（还没开始聊天）"
		if entry.conversationID != nil {
			body, err = historyMessages(call, *entry.conversationID, from, to)
		}
	case "群聊":
		header = "群聊「" + entry.title + "」· 成员 " + discussionNames(*entry.discussion) + "\n主题：\n" + entry.discussion.Topic
		body, err = historyPosts(call, *entry.discussion, from, to)
	}
	if err != nil {
		return toolText("没能读到："+err.Error(), true)
	}
	return toolText(clipHistory(header+"\n\n"+body, input.MaxChars), false)
}

func historyMessages(call historyCall, id string, from, to int64) (string, error) {
	var messages []store.ChatMessage
	if err := call("conversations.messages", map[string]string{"id": id}, &messages); err != nil {
		return "", err
	}
	lines := []string{}
	for _, message := range messages {
		text := strings.TrimSpace(message.Text)
		if text == "" || message.CreatedAt < from || message.CreatedAt > to {
			continue
		}
		who := historyAgent(&message.Agent)
		if message.Role == "user" {
			who = "用户"
		}
		lines = append(lines, fmt.Sprintf("[%s] %s：\n%s", historyStamp(message.CreatedAt), who, text))
	}
	if len(lines) == 0 {
		return "（这段时间里没有消息）", nil
	}
	return strings.Join(lines, "\n\n"), nil
}

func historyPosts(call historyCall, discussion store.Discussion, from, to int64) (string, error) {
	var posts []store.DiscussionPost
	if err := call("discussions.posts", map[string]string{"id": discussion.ID}, &posts); err != nil {
		return "", err
	}
	names := map[string]string{}
	for _, members := range [][]store.DiscussionMember{discussion.Members, discussion.FormerMembers} {
		for _, member := range members {
			names[member.ID] = member.Name
		}
	}
	lines := []string{}
	for _, post := range posts {
		text := strings.TrimSpace(post.Text)
		if post.State != "done" || text == "" || post.CreatedAt < from || post.CreatedAt > to {
			continue
		}
		who := "用户"
		if post.MemberID != nil {
			who = names[*post.MemberID]
			if who == "" {
				who = "已移除的成员"
			}
		} else if post.Kind == "notice" {
			who = "helico"
		}
		if post.Kind == "summary" {
			who += "（总结）"
		}
		lines = append(lines, fmt.Sprintf("[%s] %s：\n%s", historyStamp(post.CreatedAt), who, text))
	}
	if len(lines) == 0 {
		return "（这段时间里没有发言）", nil
	}
	return strings.Join(lines, "\n\n"), nil
}

var historyAgentLabels = map[string]string{
	"claude": "Claude Code", "codex": "Codex", "cursor": "Cursor", "opencode": "OpenCode", "pi": "Pi",
	"dsh": "DeepSeek Harness", "antigravity": "Antigravity", "zcode": "ZCode", "kimi": "Kimi Code",
	"gemini": "Gemini CLI", "codebuddy": "CodeBuddy", "codearts": "CodeArts",
}

var historyTaskStatuses = map[protocol.TaskStatus]string{
	protocol.Pending: "未执行", protocol.Running: "执行中", protocol.Review: "待验收",
	protocol.Done: "已完成", protocol.Abandoned: "已取消",
}

func historyAgent(agent *string) string {
	if agent == nil {
		return "未选 Agent"
	}
	if label := historyAgentLabels[*agent]; label != "" {
		return label
	}
	return *agent
}

func historyProjects(paths []string) string {
	if len(paths) == 0 {
		return "无项目"
	}
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
		if len(parts) > 0 {
			path = parts[len(parts)-1]
		}
		names = append(names, path)
	}
	return strings.Join(names, "、")
}

func conversationHeading(conversation store.Conversation) string {
	var paths []string
	_ = json.Unmarshal(conversation.ProjectPaths, &paths)
	return historyAgent(&conversation.Agent) + " · " + historyProjects(paths)
}

func taskHeading(task protocol.Task) string {
	paths := make([]string, 0, len(task.Repos))
	for _, repo := range task.Repos {
		paths = append(paths, repo.Path)
	}
	return historyTaskStatuses[task.Status] + " · " + historyAgent(task.Agent) + " · " + historyProjects(paths)
}

func taskHistoryHeader(task protocol.Task) string {
	header := "任务「" + task.Title + "」· " + taskHeading(task)
	if details := strings.TrimSpace(task.Details); details != "" {
		header += "\n详情：\n" + details
	}
	var attempts []struct{ Reason string }
	if json.Unmarshal(task.Attempts, &attempts) == nil && len(attempts) > 0 {
		header += fmt.Sprintf("\n重做过 %d 次", len(attempts))
		if reason := attempts[len(attempts)-1].Reason; reason != "" {
			header += "，上次的原因：" + reason
		}
	}
	if task.Status == protocol.Abandoned && task.AbandonReason != nil && *task.AbandonReason != "" {
		header += "\n取消的原因：" + *task.AbandonReason
	}
	return header
}

func discussionNames(discussion store.Discussion) string {
	names := make([]string, 0, len(discussion.Members))
	for _, member := range discussion.Members {
		names = append(names, member.Name)
	}
	return strings.Join(names, "、")
}

func historyStamp(at int64) string {
	return time.UnixMilli(at).In(time.Local).Format("2006-01-02 15:04")
}

func clipHistory(text string, limit int) string {
	units := utf16.Encode([]rune(text))
	if len(units) <= limit {
		return text
	}
	half := limit / 2
	return fmt.Sprintf("%s\n\n……（中间省略 %d 字）……\n\n%s", string(utf16.Decode(units[:half])),
		len(units)-half*2, string(utf16.Decode(units[len(units)-half:])))
}
