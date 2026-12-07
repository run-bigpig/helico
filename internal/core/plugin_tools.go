package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

type agentPluginTool struct {
	plugin.Tool
	Version string `json:"version"`
}

type pluginToolReply struct {
	Outcome string             `json:"outcome"`
	Result  *plugin.ToolResult `json:"result,omitempty"`
	Problem *plugin.Problem    `json:"problem,omitempty"`
}

func (s *Server) pluginToolCall(ctx context.Context, c *client, method string, raw json.RawMessage) (any, error) {
	if c == nil || c.pluginToolID.Load() == nil {
		return nil, protocol.Reject("plugin-tool-scope", "工具需要绑定到当前会话")
	}
	id := *c.pluginToolID.Load()
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return nil, err
	}
	tools := []agentPluginTool{}
	if conversation.TaskID == nil || conversation.ArchivedAt != nil {
		if method == "pluginTools.list" {
			return tools, nil
		}
		return nil, protocol.Reject("plugin-tool-scope", "工具只能操作已绑定任务的会话")
	}
	task, err := s.db.Task(ctx, *conversation.TaskID)
	if err != nil {
		return nil, err
	}
	var source protocol.TaskSource
	ref := sources.Ref{}
	if json.Unmarshal(task.Source, &source) == nil {
		ref = sources.Ref{Provider: source.Provider, Instance: source.Instance}
	}
	bound := ref.Valid() && protocol.IssueKey.MatchString(source.Key)
	readOnly := conversation.PlanOnly || conversation.WorkspaceReadOnly || conversation.DiscussionID != nil ||
		conversation.ChatOptions.PermissionMode != nil && *conversation.ChatOptions.PermissionMode == "readOnly"
	if method == "pluginTools.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		if bound {
			list, version, err := s.sources.Tools(ctx, ref)
			if err == nil {
				for _, tool := range list {
					if !readOnly || tool.Access == "read" {
						tools = append(tools, agentPluginTool{Tool: tool, Version: version})
					}
				}
			}
		}
		return tools, nil
	}
	if !bound {
		return nil, protocol.Reject("plugin-tool-scope", "当前任务没有绑定来源")
	}
	var request struct {
		Name, Version string
		Arguments     json.RawMessage
	}
	if _, err := object(raw); err != nil || json.Unmarshal(raw, &request) != nil || request.Name == "" ||
		len(request.Name) > 64 || len(request.Version) > 80 {
		return nil, invalid("invalid plugin tool request")
	}
	prepared, err := s.sources.PrepareTool(ctx, ref, source.Key, request.Name, request.Version, request.Arguments, !readOnly)
	if err != nil {
		return pluginToolFailure(err), nil
	}
	if prepared.Tool.Access == "read" {
		result, err := s.sources.CallTool(ctx, prepared, "")
		if err != nil {
			return pluginToolFailure(err), nil
		}
		return pluginToolReply{Outcome: "succeeded", Result: &result}, nil
	}
	if source.URL != prepared.URL {
		return pluginToolFailure(&plugin.Problem{Code: "target-changed", Message: "已绑定工作项的链接发生变化，请重新从来源打开任务"}), nil
	}
	stage, turn, err := s.pluginToolTurn(conversation, task)
	if err != nil {
		return nil, err
	}
	return s.writePluginTool(ctx, stage, turn, task, ref, prepared)
}

func (s *Server) pluginToolTurn(conversation store.Conversation, task protocol.Task) (*chatSession, string, error) {
	stage := s.activeTaskToolStage(conversation, task)
	if stage != nil {
		stage.mu.Lock()
		turn := stage.chat.turnRef
		readOnly := stage.chat.permission == "plan" || stage.chat.permission == "readOnly"
		stage.mu.Unlock()
		if turn != "" && !readOnly {
			return stage, turn, nil
		}
	}
	return nil, "", protocol.Reject("plugin-tool-scope", "只有正在运行且允许写入的任务回合可以操作来源")
}

func (s *Server) writePluginTool(ctx context.Context, stage *chatSession, turn string, task protocol.Task, ref sources.Ref, prepared sources.PreparedTool) (pluginToolReply, error) {
	name := prepared.Tool.FullName()
	target := sha256.Sum256(encodeJSON([]any{ref, prepared.ScopeID, prepared.Key, prepared.URL, name, prepared.Arguments}))
	targetHash := hex.EncodeToString(target[:])
	operation := sha256.Sum256(encodeJSON([]string{stage.conversationID, stage.chat.stageID, turn, targetHash}))
	operationID := hex.EncodeToString(operation[:])
	existing, err := s.db.PluginToolWrite(ctx, operationID, targetHash)
	if err != nil {
		return pluginToolReply{}, err
	}
	if existing.Status != "" {
		return existingPluginToolReply(existing, prepared.URL), nil
	}

	ask := chatAsk{Kind: "plugin-tool-write", Title: prepared.Tool.Description, Host: name,
		Detail: prepared.URL + "\n" + string(prepared.Arguments)}
	outcome, err := s.approveExternalWrite(ctx, stage, operation, ask)
	if err != nil || outcome != "allowed" {
		return pluginToolReply{Outcome: outcome}, err
	}
	conversation, err := s.db.Conversation(ctx, stage.conversationID)
	if err != nil {
		return pluginToolReply{}, err
	}
	currentTask, err := s.db.Task(ctx, task.ID)
	if err != nil {
		return pluginToolReply{}, err
	}
	currentStage, currentTurn, err := s.pluginToolTurn(conversation, currentTask)
	if err != nil {
		return pluginToolReply{}, err
	}
	if currentStage != stage || currentTurn != turn || conversation.PlanOnly || conversation.WorkspaceReadOnly ||
		conversation.DiscussionID != nil || conversation.ChatOptions.PermissionMode != nil &&
		*conversation.ChatOptions.PermissionMode == "readOnly" || string(currentTask.Source) != string(task.Source) {
		return pluginToolReply{}, protocol.Reject("plugin-tool-scope", "确认期间当前任务或权限发生变化")
	}
	existing, err = s.db.ClaimPluginToolWrite(ctx, operationID, targetHash)
	if err != nil {
		return pluginToolReply{}, err
	}
	if existing.Status != "" {
		return existingPluginToolReply(existing, prepared.URL), nil
	}

	callCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-stage.done:
			stop()
		case <-callCtx.Done():
		}
	}()
	result, callErr := s.sources.CallTool(callCtx, prepared, operationID)
	stop()
	reply := pluginToolReply{Outcome: "succeeded", Result: &result}
	if callErr != nil {
		var problem *plugin.Problem
		if errors.As(callErr, &problem) && problem.Code != "write-unknown" && problem.Code != "changing" {
			reply = pluginToolFailure(callErr)
		} else {
			reply = existingPluginToolReply(store.PluginToolWrite{Status: "unknown"}, prepared.URL)
		}
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.db.FinishPluginToolWrite(saveCtx, operationID, reply.Outcome, encodeJSON(reply)); err != nil {
		log.Printf("Record plugin tool write %s: %v", operationID, err)
		return existingPluginToolReply(store.PluginToolWrite{Status: "unknown"}, prepared.URL), nil
	}
	if reply.Outcome == "succeeded" {
		s.sources.RefreshToolInbox(ref)
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer cancel()
		summary, err := s.sourceUpdates.Refresh(refreshCtx, store.SourceTarget{Kind: "task", ID: task.ID})
		if err == nil && summary.Problem == nil && !summary.Supported {
			var refreshed protocol.Task
			refreshed, err = s.sources.Resync(refreshCtx, task.ID)
			if err == nil {
				s.taskChanged(refreshed)
			}
		}
		if err != nil || summary.Problem != nil {
			reply.Result.Message += "\n写入已完成，来源快照将在后续刷新。"
		}
	}
	return reply, nil
}

func existingPluginToolReply(write store.PluginToolWrite, url string) pluginToolReply {
	var reply pluginToolReply
	switch write.Status {
	case "sending":
		return pluginToolReply{Outcome: "sending"}
	case "succeeded", "failed":
		if json.Unmarshal(write.Result, &reply) == nil {
			return reply
		}
	}
	return pluginToolReply{Outcome: "unknown", Problem: &plugin.Problem{
		Code: "write-unknown", Message: "外部写入结果未知，Helico 已保留重复提交保护。请在工作项中核对 " + url,
	}}
}

func pluginToolFailure(err error) pluginToolReply {
	var problem *plugin.Problem
	if !errors.As(err, &problem) {
		problem = &plugin.Problem{Code: "request-failed", Message: "来源工具执行失败"}
	}
	return pluginToolReply{Outcome: "failed", Problem: problem}
}
