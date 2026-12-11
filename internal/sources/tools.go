package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"helico/internal/plugins"
	"helico/internal/protocol"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

type toolGrant struct {
	Connection string   `json:"connection"`
	Scopes     []string `json:"scopes"`
}

func connectionFingerprint(provider plugins.Source, settings map[string]string, credential *store.Credential) string {
	if credential == nil {
		return ""
	}
	binding := map[string]string{}
	for _, field := range fields(provider) {
		if field.BindsCredential {
			binding[field.Key] = settings[field.Key]
		}
	}
	raw, _ := json.Marshal([]any{provider.PluginID, binding, credential})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (grant *toolGrant) allowed(provider plugins.Source, settings map[string]string, credential *store.Credential) []string {
	if grant == nil || grant.Connection != connectionFingerprint(provider, settings, credential) {
		return nil
	}
	return grant.Scopes
}

func (s *Service) Tools(ctx context.Context, ref Ref) ([]plugin.Tool, string, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return nil, "", err
	}
	tools := []plugin.Tool{}
	for _, tool := range connection.provider.Tools {
		if tool.Access == "read" || len(connection.toolScopes) > 0 {
			tools = append(tools, tool)
		}
	}
	return tools, connection.provider.Version, nil
}

func (s *Service) ToolScopes(ctx context.Context, ref Ref) ([]plugin.ToolScope, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return nil, err
	}
	return s.listToolScopes(ctx, connection)
}

func (s *Service) listToolScopes(ctx context.Context, connection sourceConnection) ([]plugin.ToolScope, error) {
	raw, err := s.runIssueCall(ctx, connection, pluginv1.Operation_OPERATION_TOOL_SCOPES, map[string]any{})
	if err != nil {
		return nil, err
	}
	var scopes []plugin.ToolScope
	if json.Unmarshal(raw, &scopes) != nil || scopes == nil || len(scopes) > 1000 {
		return nil, errors.New("invalid source tool scopes")
	}
	seen := map[string]bool{}
	for _, scope := range scopes {
		if !protocol.IssueKey.MatchString(scope.ID) || strings.TrimSpace(scope.Name) == "" ||
			protocol.ClipText(scope.Name, 200) != scope.Name || seen[scope.ID] {
			return nil, errors.New("invalid source tool scope")
		}
		seen[scope.ID] = true
	}
	return scopes, nil
}

func (s *Service) SetToolScopes(ctx context.Context, ref Ref, ids []string) (Descriptor, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return Descriptor{}, err
	}
	if len(ids) > 0 {
		options, err := s.listToolScopes(ctx, connection)
		if err != nil {
			return Descriptor{}, err
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] || !slices.ContainsFunc(options, func(scope plugin.ToolScope) bool { return scope.ID == id }) {
				return Descriptor{}, &plugin.Problem{Code: "invalid-settings", Message: "请选择当前账号可操作的项目或仓库"}
			}
			seen[id] = true
		}
	}
	config, err := s.saveToolScopes(ctx, ref, connection, ids)
	if err != nil {
		return Descriptor{}, err
	}
	s.changed()
	return s.describe(ctx, connection.provider, config), nil
}

func (s *Service) saveToolScopes(ctx context.Context, ref Ref, connection sourceConnection, ids []string) (configFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return configFile{}, ctx.Err()
	}
	if connection.state.ctx.Err() != nil {
		return configFile{}, &plugin.Problem{Code: "changing", Message: "来源配置已变更，请重试"}
	}
	config, err := readConfig(s.home)
	if err != nil {
		return config, err
	}
	instance, found := configured(config, connection.provider, ref)
	if !found {
		return config, errors.New("source instance is unavailable")
	}
	instance.ToolGrant = nil
	if len(ids) > 0 {
		instance.ToolGrant = &toolGrant{Connection: connection.fingerprint, Scopes: slices.Clone(ids)}
	}
	if err := config.save(s.home, instance); err != nil {
		return config, err
	}
	s.reset(ref)
	return config, nil
}

// PrepareTool binds validated tool arguments to the current connection and issue.
func (s *Service) PrepareTool(ctx context.Context, ref Ref, key, name, version string, arguments json.RawMessage, allowWrite bool) (PreparedTool, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return PreparedTool{}, err
	}
	if version != connection.provider.Version {
		return PreparedTool{}, &plugin.Problem{Code: "tool-version-changed", Message: "插件版本已变更，请重新连接会话工具"}
	}
	index := slices.IndexFunc(connection.provider.Tools, func(tool plugin.Tool) bool { return tool.FullName() == name })
	if index < 0 {
		return PreparedTool{}, &plugin.Problem{Code: "tool-unavailable", Message: "任务来源没有提供这个工具"}
	}
	tool := connection.provider.Tools[index]
	if tool.Access == "write" && (!allowWrite || len(connection.toolScopes) == 0) {
		return PreparedTool{}, &plugin.Problem{Code: "write-forbidden", Message: "当前会话或来源未授予写入权限"}
	}
	arguments, err = plugins.ValidateToolArguments(tool, arguments)
	if err != nil {
		return PreparedTool{}, &plugin.Problem{Code: "invalid-arguments", Message: err.Error()}
	}
	prepared := PreparedTool{Tool: tool, Arguments: arguments, Key: key, connection: connection}
	if tool.Access == "write" {
		raw, err := s.runIssueCall(ctx, connection, pluginv1.Operation_OPERATION_TOOL_TARGET, map[string]any{"key": key})
		if err != nil {
			return PreparedTool{}, err
		}
		var target plugin.ToolTarget
		if json.Unmarshal(raw, &target) != nil || !protocol.IssueKey.MatchString(target.ScopeID) || !protocol.WebURL(target.URL, 2000) {
			return PreparedTool{}, errors.New("invalid source tool target")
		}
		if !slices.Contains(connection.toolScopes, target.ScopeID) {
			return PreparedTool{}, &plugin.Problem{Code: "write-forbidden", Message: "当前工作项所在项目或仓库未授予写入权限"}
		}
		prepared.ScopeID, prepared.URL = target.ScopeID, target.URL
	}
	return prepared, nil
}

type PreparedTool struct {
	Tool       plugin.Tool
	Arguments  json.RawMessage
	Key        string
	ScopeID    string
	URL        string
	connection sourceConnection
}

func (s *Service) CallTool(ctx context.Context, prepared PreparedTool, operationID string) (plugin.ToolResult, error) {
	raw, err := s.runIssueCall(ctx, prepared.connection, pluginv1.Operation_OPERATION_CALL_TOOL, map[string]any{
		"key": prepared.Key, "tool": prepared.Tool.Name, "arguments": prepared.Arguments,
		"scopeId": prepared.ScopeID, "operationId": operationID,
	})
	if err != nil {
		return plugin.ToolResult{}, err
	}
	var result plugin.ToolResult
	if len(raw) > 128*1024 || json.Unmarshal(raw, &result) != nil || strings.TrimSpace(result.Message) == "" ||
		protocol.ClipText(result.Message, 4000) != result.Message {
		return plugin.ToolResult{}, errors.New("invalid source tool result")
	}
	if len(result.Data) != 0 {
		var object map[string]json.RawMessage
		if json.Unmarshal(result.Data, &object) != nil || object == nil {
			return plugin.ToolResult{}, errors.New("invalid source tool result data")
		}
	}
	return result, nil
}

func (s *Service) RefreshToolInbox(ref Ref) { s.queueInboxRefresh(ref) }
