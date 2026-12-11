package core

import (
	"context"
	"encoding/json"
	"runtime"

	"helico/internal/protocol"
)

func (s *Server) systemHello(ctx context.Context, c *client, raw map[string]json.RawMessage) (any, error) {
	var issues taskParamIssues
	issues.integerValue(raw["protocolVersion"], []any{"protocolVersion"})
	if err := issues.err(); err != nil {
		return nil, err
	}
	clientSpec := raw["client"]
	if c != nil && c.gateway {
		var version int
		if json.Unmarshal(raw["protocolVersion"], &version) != nil || version != protocol.Version {
			return nil, protocol.Reject("mobile-version", "the gateway requires the current Core protocol version")
		}
		if err := s.authorizeMobile(ctx, c, clientSpec); err != nil {
			return nil, err
		}
		return map[string]any{
			"protocolVersion": protocol.Version, "serverVersion": protocol.AppVersion,
			"features": []string{"mobile", "remote-access-v1", "remote-access-https", "task-start", "task-launch-options", "task-cancel", "task-conversation-summaries",
				"conversation-worktrees", "conversation-start-branch", "deferred-conversation-start", "conversation-configuration", "chat-images", "chat-options", "environment", "mobile-handoff", "handoff-model", "handoff-mode", "handoff-images"},
		}, nil
	} else if len(clientSpec) != 0 && (c == nil ||
		c.channelToolID.Load() == nil && c.pullRequestToolID.Load() == nil && c.pluginToolID.Load() == nil && c.terminalToolID.Load() == nil && c.dshTools.Load() == nil && c.piTools.Load() == nil) {
		if _, err := object(clientSpec); err != nil {
			return nil, invalid("client must be an object")
		}
		return nil, protocol.Reject("client-unavailable", "the requested client scope is unavailable")
	}
	features := []string{"task-conversation-summaries", "task-conversation-rows", "task-start", "task-launch-options", "task-launch", "task-references", "project-config", "project-config-edit",
		"conversation-worktrees", "conversation-start-branch", "deferred-conversation-start", "conversation-pin", "conversation-configuration", "conversation-fork",
		"conversation-archive", "worktrees", "archived-worktrees", "session-import",
		"file-preview", "file-editor", "project-files", "find-file", "file-mentions", "plugins", "plugin-packages", "plugin-pages",
		"plugin-agent-tools", "source-issue-preview", "source-comments-v1", "source-investigate", "source-investigate-images",
		"source-auto-investigation", "inline-visualizations", "browser", "bookmarks", "browser-history", "browser-sites", "agent-profiles",
		"direct-agent-calls", "agent-call-resume", "delegation-worktree", "agent-profile-delegation-mode",
		"browser-collaboration", "browser-file-transfers", "plugin-browser-sessions", "chat-images", "pasted-text", "attachment-sweep", "wire-log",
		"conversation-todos", "todo-overview", "conversation-references", "task-cancel", "task-redo-in-place", "chat-options", "prompt-suggestions", "chat-catalog-problem", "environment", "plan-modes",
		"task-handoff", "handoff-model", "handoff-mode", "handoff-images", "chat-references",
		"model-providers", "model-provider-models", "model-provider-headers", "provider-model-images", "agent-accounts", "account-keys", "agent-model-bindings", "account-model-catalog", "conversation-model-account", "git-favorites", "git-branch-browser",
		"git-management", "git-projects", "git-commit-branches", "git-commit-actions", "git-update", "git-push-target", "git-working-changes",
		"git-cherry-pick", "git-amend", "git-force-push", "git-rebase", "commit-message", "git-staged-commit-message",
		"conversation-branches", "conversation-commit-push", "conversation-commit-steps", "terminal-commands", "agent-terminals", "ports", "chat-commands", "chat-command-pins",
		"release-idle-chats", "conversation-projects", "terminal-color-prompt", "schedules", "schedule-images", "task-auto-run", "routines", "usage-limit",
		"usage-analytics", "dashboard", "agent-stats", "conversation-stats", "translate", "small-model-stats", "conversation-helper", "discussions", "discussion-format-suggest", "discussion-roster-suggest", "discussion-meeting", "discussion-media", "discussion-member-permissions", "discussion-members", "discussion-projects",
		"discussion-topics", "discussion-requirements", "discussion-model-providers", "discussion-archive", "discussion-formats",
		"squads", "squad-leader-planning", "squad-calls", "knowledge-base", "knowledge-base-kind",
		"skills-library", "skills-search", "skills-activation", "skills-local", "agent-cli-maintenance"}
	if browserSkillAvailable() {
		features = append(features, "browser-skill")
	}
	if s.mobile.Load() != nil {
		features = append(features, "mobile", "remote-access-v1", "remote-access-https")
	}
	if s.imageEndpoint.Token != "" {
		features = append(features, "image-cli", "image-cli-responses")
	}
	if s.awake != nil {
		features = append(features, "keep-awake")
	}
	if service := s.channels.Load(); service != nil && service.canRun {
		features = append(features, "channels", "channel-readiness", "channel-tasks")
	}
	if s.mcpServers != nil {
		features = append(features, "mcp-servers")
	}
	if s.pets != nil {
		features = append(features, "pets")
	}
	if s.projectStar != nil {
		features = append(features, "project-star")
	}
	if _, program := antigravityInstallation(s.dataHome); program != "" {
		features = append(features, "agent-cli-installation")
	}
	if s.pullRequestStarted.Load() {
		features = append(features, "pull-requests", "pull-request-base-branches")
	}
	if entries, err := s.plugins.AvailableRecommendations(); err == nil && len(entries) > 0 {
		features = append(features, "plugin-recommendations")
	}
	return map[string]any{
		"protocolVersion": protocol.Version, "serverVersion": protocol.AppVersion, "features": features,
		"home": map[string]any{"path": s.home, "windows": runtime.GOOS == "windows"},
	}, nil
}
