package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/channels"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) checkScopedClient(ctx context.Context, client *client, method string, params json.RawMessage) error {
	if client == nil || client.gateway {
		return nil
	}
	client.scopeMu.Lock()
	defer client.scopeMu.Unlock()
	if client.channelToolID.Load() != nil {
		if method != "channelTools.call" {
			return protocol.Reject("channel-tool-scope", "this connection only serves channel tools")
		}
		return nil
	}
	if client.pluginToolID.Load() != nil {
		if method == "pluginTools.list" || method == "pluginTools.call" {
			return nil
		}
		return protocol.Reject("plugin-tool-scope", "this connection only serves plugin tools")
	}
	if id := client.pullRequestToolID.Load(); id != nil {
		return s.checkPullRequestToolScope(ctx, *id, method, params)
	}
	if id := client.terminalToolID.Load(); id != nil {
		var input struct{ ConversationID string }
		if (method == "terminals.run" || method == "terminals.read" || method == "terminals.stop") &&
			json.Unmarshal(params, &input) == nil && input.ConversationID == *id {
			return nil
		}
		return protocol.Reject("terminal-tool-scope", "the request is outside the terminal connection scope")
	}
	if client.dshTools.Load() != nil {
		if !slices.Contains([]string{"dshTools.question", "dshTools.reviewPlan", "dshTools.changeFile", "dshTools.approveFile",
			"dshTools.approveMCP", "dshTools.approveCommand", "dshTools.commandScope", "dshTools.jobControl", "dshTools.jobFinished"}, method) {
			return protocol.Reject("dsh-tool-scope", "this connection only serves DSH tools")
		}
		return nil
	}
	if client.piTools.Load() != nil {
		if !slices.Contains([]string{"piTools.authorize", "piTools.changeFile", "piTools.commandScope"}, method) {
			return protocol.Reject("pi-tool-scope", "this connection only serves Pi tools")
		}
		return nil
	}
	firstCall := !client.seenMethod
	client.seenMethod = true
	if method == "channelTools.call" {
		return protocol.Reject("channel-tool-scope", "channel tools require a scoped connection")
	}
	if method != "system.hello" {
		return nil
	}
	var hello struct {
		ProtocolVersion *int
		Client          struct{ Kind, ConversationID, StageID string }
	}
	if json.Unmarshal(params, &hello) != nil {
		return nil
	}
	if hello.Client.Kind == "dsh-tools" {
		if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version ||
			!channelUUID(hello.Client.ConversationID) || !channelUUID(hello.Client.StageID) {
			return protocol.Reject("dsh-tool-scope", "connect with a DSH stage using the current protocol")
		}
		client.dshTools.Store(&agentToolScope{conversationID: hello.Client.ConversationID, stageID: hello.Client.StageID})
		return nil
	}
	if hello.Client.Kind == "pi-tools" {
		if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version ||
			!channelUUID(hello.Client.ConversationID) || !channelUUID(hello.Client.StageID) {
			return protocol.Reject("pi-tool-scope", "connect with a Pi stage using the current protocol")
		}
		client.piTools.Store(&agentToolScope{conversationID: hello.Client.ConversationID, stageID: hello.Client.StageID})
		return nil
	}
	if hello.Client.Kind == "plugin-tools" {
		if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version || !channelUUID(hello.Client.ConversationID) {
			return protocol.Reject("plugin-tool-scope", "connect with a conversation using the current protocol")
		}
		if _, err := s.db.Conversation(ctx, hello.Client.ConversationID); err != nil {
			return err
		}
		client.pluginToolID.Store(&hello.Client.ConversationID)
		return nil
	}
	if hello.Client.Kind == "pull-request-tools" {
		if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version || !channelUUID(hello.Client.ConversationID) {
			return protocol.Reject("pull-request-tool-scope", "connect with a conversation using the current protocol")
		}
		if _, err := s.db.Conversation(ctx, hello.Client.ConversationID); err != nil {
			return err
		}
		client.pullRequestToolID.Store(&hello.Client.ConversationID)
		return nil
	}
	if hello.Client.Kind == "terminal-tools" {
		if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version || !channelUUID(hello.Client.ConversationID) {
			return protocol.Reject("terminal-tool-scope", "connect with a conversation using the current protocol")
		}
		if _, err := s.db.Conversation(ctx, hello.Client.ConversationID); err != nil {
			return err
		}
		client.terminalToolID.Store(&hello.Client.ConversationID)
		return nil
	}
	if hello.Client.Kind != "channel-tools" {
		return nil
	}
	if !firstCall || hello.ProtocolVersion == nil || *hello.ProtocolVersion != protocol.Version || !channelUUID(hello.Client.ConversationID) {
		return protocol.Reject("channel-tool-scope", "connect with a channel conversation using the current protocol")
	}
	if s.channels.Load() == nil {
		return protocol.Reject("channels-unavailable", "the channel gateway is unavailable")
	}
	conversation, err := s.db.Conversation(ctx, hello.Client.ConversationID)
	if err != nil {
		return err
	}
	if string(conversation.Channel) == "null" {
		return protocol.Reject("channel-tool-scope", "the conversation does not belong to a channel")
	}
	client.channelToolID.Store(&hello.Client.ConversationID)
	return nil
}

func (s *Server) callChannelTool(ctx context.Context, client *client, raw json.RawMessage) (channels.ToolResult, error) {
	var input struct {
		ConversationID, Tool string
		Arguments            json.RawMessage
	}
	if client == nil || json.Unmarshal(raw, &input) != nil ||
		input.Tool == "" || protocol.ClipText(input.Tool, 100) != input.Tool {
		return channels.ToolResult{}, invalid("invalid channel tool parameters")
	}
	id := client.channelToolID.Load()
	service := s.channels.Load()
	if id == nil || *id != input.ConversationID || service == nil {
		return channels.ToolResult{}, protocol.Reject("channel-tool-scope", "the conversation is outside the connection scope")
	}
	active, channel, err := s.channelToolScope(ctx, *id)
	if err != nil {
		return channels.ToolResult{}, err
	}

	var result channels.ToolResult
	if !channelToolAllows(active, channel) {
		result = channels.ToolResult{Text: "提问人或聊天已不在接入的授权范围内。", IsError: true}
	} else if input.Tool == "task_create" {
		service.mu.Lock()
		result = s.collectChannelTask(ctx, active, input.Arguments)
		service.mu.Unlock()
	} else {
		result = channels.RunProjectTool(ctx, channel.ProjectPaths, input.Tool, input.Arguments)
		if !result.IsError {
			now, updated, err := s.channelToolScope(ctx, *id)
			if err != nil || active.RequestID != now.RequestID || !channelToolAllows(now, updated) ||
				!slices.Equal(channel.ProjectPaths, updated.ProjectPaths) {
				result = channels.ToolResult{Text: "该提问的授权范围已变更。", IsError: true}
			}
		}
	}
	target := result.Target
	if result.IsError {
		// The owner can identify the refused operation without recording an
		// arbitrary object that might contain credentials sent by the agent.
		var args struct{ Path string }
		_ = json.Unmarshal(input.Arguments, &args)
		target = protocol.ClipText(args.Path, 200) + " ✗"
	}
	if err := s.db.AddChannelToolCall(ctx, active.RequestID, input.Tool, target, len(result.Text)); err != nil {
		return channels.ToolResult{}, err
	}
	return result, nil
}

func (s *Server) channelToolScope(ctx context.Context, id string) (store.ChannelToolContext, store.SavedChannel, error) {
	active, err := s.db.ChannelToolContext(ctx, id)
	if err != nil {
		return active, store.SavedChannel{}, protocol.Reject("channel-request-gone", "只能在处理当前提问时调用工具。")
	}
	config, err := s.db.Channel(ctx, active.ChannelID)
	return active, config, err
}

func channelToolAllows(active store.ChannelToolContext, channel store.SavedChannel) bool {
	return channel.Enabled && channel.Tenant != nil && *channel.Tenant == active.Tenant &&
		slices.Contains(channel.AllowedUsers, active.Asker) &&
		(active.Direct && channel.AllowDirect || !active.Direct && slices.Contains(channel.AllowedPlaces, active.Place))
}

func (s *Server) collectChannelTask(ctx context.Context, previous store.ChannelToolContext, raw json.RawMessage) channels.ToolResult {
	fail := func(message string) channels.ToolResult { return channels.ToolResult{Text: message, IsError: true} }
	active, config, err := s.channelToolScope(ctx, previous.ConversationID)
	if err != nil || previous.RequestID != active.RequestID {
		return fail("只能在处理当前提问时创建任务。")
	}
	if !channelToolAllows(active, config) || !isTrue(config.AllowTaskCreation) {
		return fail("这个接入没有允许创建任务，请主人在聊天平台接入设置中开启。")
	}
	var input struct {
		Title, Details string
		Projects       []string
	}
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || len(fields) != 3 || !normalizedTitle(&input.Title) ||
		strings.TrimSpace(input.Details) == "" || textLength(input.Details) > 100_000 ||
		len(input.Projects) == 0 || len(input.Projects) > protocol.MaxTaskRepos {
		return fail("参数不对：请提供标题、任务详情和项目名。")
	}
	for field := range fields {
		if field != "title" && field != "details" && field != "projects" {
			return fail("参数不对：请提供标题、任务详情和项目名。")
		}
	}
	paths := []string{}
	for _, name := range input.Projects {
		project := channels.ProjectPath(config.ProjectPaths, name)
		if project == "" {
			return fail("只能为授权项目创建任务；用 project_list 查看项目名，不能传路径。")
		}
		if !slices.Contains(paths, project) {
			paths = append(paths, project)
		}
	}
	source := protocol.TaskChannelSource{
		ChannelID: active.ChannelID, RequestID: active.RequestID, ConversationID: active.ConversationID,
		Platform: config.Platform, Tenant: active.Tenant, Asker: active.Asker, Place: active.Place, MessageID: active.MessageID,
		Text: active.Text, CreatedAt: active.CreatedAt,
	}
	task, err := s.db.SaveTask(ctx, uuid.NewString(), true, func(task *protocol.Task, _ func(string) (protocol.Task, error)) error {
		task.Title, task.Details, task.ChannelSource = input.Title, strings.TrimSpace(input.Details), encodeJSON(source)
		return updateRepos(task, paths, s.home)
	})
	if err != nil {
		var rejected *protocol.RPCError
		if errors.As(err, &rejected) {
			return fail(rejected.Message)
		}
		return fail("任务创建失败。")
	}
	s.taskChanged(task)
	short := task.ID[:min(8, len(task.ID))]
	message := "任务已记录，等待主人开始执行。"
	if task.Status != protocol.Pending {
		message = "这条消息已创建过任务，返回当前任务，不会再次创建。"
	}
	return channels.ToolResult{
		Text:   string(encodeJSON(map[string]string{"id": task.ID, "number": short, "title": task.Title, "status": string(task.Status), "message": message})),
		Target: "任务 " + short + "：" + task.Title,
	}
}
