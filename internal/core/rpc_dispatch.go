package core

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) dispatch(ctx context.Context, c *client, method string, params json.RawMessage) (any, error) {
	if c != nil && c.gateway {
		if err := s.checkMobileCall(ctx, c, method, params); err != nil {
			return nil, err
		}
	}
	if err := s.checkScopedClient(ctx, c, method, params); err != nil {
		return nil, err
	}
	if method == "channelTools.call" {
		return s.callChannelTool(ctx, c, params)
	}
	switch method {
	case "dshTools.question", "dshTools.reviewPlan", "dshTools.approveFile", "dshTools.approveMCP", "dshTools.approveCommand":
		return s.dshInteraction(ctx, c, method, params)
	case "dshTools.changeFile":
		return s.dshChangeFile(ctx, c, params)
	case "dshTools.commandScope":
		return s.dshCommandScope(ctx, c, params)
	case "dshTools.jobControl":
		return true, s.authorizeDSHJobControl(ctx, c)
	case "dshTools.jobFinished":
		return true, s.dshJobFinished(ctx, c, params)
	case "piTools.authorize":
		return true, s.authorizePiMCP(ctx, c, params)
	case "piTools.changeFile":
		return s.piChangeFile(ctx, c, params)
	case "piTools.commandScope":
		return s.piCommandScope(ctx, c, params)
	}
	switch method {
	case "mobile.status", "mobile.setEnabled", "mobile.setPushUrl",
		"mobile.beginPairing", "mobile.confirmPairing", "mobile.cancelPairing", "mobile.setAccess", "mobile.revoke",
		"mobile.setFeishu", "mobile.removeFeishu":
		if s.mobile.Load() == nil {
			return nil, &protocol.RPCError{Code: -32601, Message: "unknown method " + method}
		}
		return s.mobileCall(method, params)
	case "system.retireLocalCore":
		time.AfterFunc(50*time.Millisecond, s.cancel)
		return terminalOK, nil
	case "system.hello", "tasks.list", "tasks.get", "tasks.startOptions", "tasks.branches", "tasks.create", "tasks.update",
		"tasks.move", "tasks.start", "tasks.resumeChat", "tasks.handoff", "tasks.submit", "tasks.savePlan", "tasks.cancel", "tasks.reopen", "tasks.redo", "tasks.addImages",
		"tasks.updateImage", "tasks.removeImage", "tasks.delete", "tasks.changes", "tasks.diff", "conversations.list",
		"projects.branches", "projects.recent", "repos.recent", "projects.forget", "repos.forget":
		return s.recordsCall(ctx, c, method, params)
	case "terminals.list", "terminals.open", "terminals.close", "sessions.attach", "sessions.detach", "sessions.write", "sessions.resize":
		return s.terminalCall(ctx, c, method, params)
	case "terminals.run", "terminals.read", "terminals.stop":
		return s.agentTerminalCall(ctx, method, params)
	case "ports.list", "ports.stop":
		return s.portCall(ctx, method, params)
	case "projects.config", "projects.trustConfig", "projects.writeConfig", "projects.suggestConfig":
		return s.projectConfigCall(ctx, method, params)
	case "knowledge.vaults", "knowledge.inspect":
		return s.knowledgeCall(method, params)
	case "skills.list", "skills.recommended", "skills.local", "skills.search", "skills.install",
		"skills.setActivation", "skills.readme", "skills.checkUpdate", "skills.update", "skills.rollback", "skills.remove":
		return s.skillsCall(ctx, method, params)
	case "agentProfiles.list", "agentProfiles.save", "agentProfiles.archive", "agentProfiles.available":
		return s.agentProfilesCall(ctx, method, params)
	case "agentCalls.list":
		return s.listAgentCalls(ctx, params)
	case "agentCalls.targets":
		return s.agentDelegationTargets(ctx, params)
	case "agentCalls.resumeCheck":
		return s.chechelicoCallResume(ctx, params)
	case "agentCalls.dispatch", "agentCalls.cancel", "agentCalls.resume":
		return s.changeAgentCall(ctx, method, params)
	case "squadCalls.targets", "squadCalls.dispatch", "squadCalls.list", "squadCalls.cancel":
		return s.squadCallsRPC(ctx, method, params)
	case "squads.list", "squads.create", "squads.update", "squads.archive":
		return s.squadCatalogCall(ctx, method, params)
	case "squads.runs", "squads.activeRuns":
		return s.squadRunHistory(ctx, method, params)
	case "squads.start":
		fields, err := object(params)
		var id string
		if err != nil || json.Unmarshal(fields["id"], &id) != nil || id == "" {
			return nil, invalid("expected a task ID")
		}
		return s.performTaskOperation(ctx, id, method, fields)
	case "squads.roster":
		return s.squadRoster(ctx, params)
	case "squads.dispatch", "squads.finish", "squads.retry":
		return s.squadWorkCall(ctx, method, params)
	case "squads.control":
		return s.squadControl(s.ctx, params)
	case "imageSettings.get", "imageSettings.save":
		if c != nil && c.gateway {
			return nil, protocol.Reject("permission-denied", "image settings are available in the desktop app")
		}
		return s.imageSettingsCall(method, params)
	case "modelProviders.list", "modelProviders.save", "modelProviders.remove", "modelProviders.probe", "modelProviders.fetchModels":
		return s.modelProviderCall(ctx, method, params)
	case "accounts.list", "accounts.add", "accounts.setKey", "accounts.login", "accounts.rename", "accounts.remove", "accounts.activate", "accounts.setAutoSwitch":
		return s.accountsCall(ctx, method, params)
	case "agents.setDefaultModel":
		return s.setAgentDefaultModel(ctx, params)
	case "conversations.setModel":
		return s.setConversationModel(ctx, params)
	case "channels.list", "channels.save", "channels.remove", "channels.requests", "channels.toolCalls", "channels.readiness":
		return s.channelCall(ctx, method, params)
	case "mcpServers.list", "mcpServers.save", "mcpServers.setEnabled", "mcpServers.remove", "mcpServers.probe",
		"mcpServers.importable", "mcpServers.import":
		return s.mcpCall(ctx, method, params)
	case "todos.list", "todos.open", "todos.add", "todos.check", "todos.edit", "todos.remove":
		return s.todoCall(ctx, method, params)
	case "usage.list", "usage.refresh":
		kinds, err := parseUsageKinds(params)
		if err != nil {
			return nil, err
		}
		if method == "usage.refresh" {
			s.wakeResetAnnouncements()
			s.refreshAgentUsage(ctx)
		}
		return s.listAgentUsage(c, kinds), nil
	case "usage.automation", "usage.configureAutomation", "usage.retryReset", "usage.useResetCredit":
		return s.usageAutomationCall(ctx, method, params)
	case "usage.forecasts":
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
		return s.usageForecasts(ctx)
	case "usage.history":
		return s.usageHistory(ctx, params, time.Now())
	case "usage.scan":
		if _, err := object(params); err != nil {
			return nil, invalid("expected scan parameters")
		}
		return s.runUsageScan(ctx)
	case "dashboard.stats", "agents.stats", "agents.conversationStats":
		return s.dashboardCall(ctx, method, params)
	case "conversations.translate":
		return s.translateConversation(ctx, params)
	case "system.chatSettings", "system.setChatSettings":
		return s.chatSettingsCall(method, params)
	case "debug.wire", "debug.watchWire", "debug.unwatchWire", "debug.wireUsage", "debug.clearWire":
		return s.wireLogCall(ctx, c, method, params)
	case "routines.list", "routines.create", "routines.update", "routines.delete", "routines.runNow", "routines.runs", "routines.markSeen", "routines.markAllSeen":
		return s.routineCall(ctx, method, params)
	case "schedules.list", "schedules.create", "schedules.update", "schedules.reorder", "schedules.cancel", "schedules.runNow", "schedules.clear":
		return s.scheduleCall(ctx, method, params)
	case "system.awakeStatus", "system.setAwakeMode":
		return s.awakeCall(ctx, method, params)
	case "chatCommands.list", "chatCommands.save", "chatCommands.pin", "chatCommands.delete",
		"terminalCommands.list", "terminalCommands.save", "terminalCommands.delete":
		return s.savedCommandCall(ctx, method, params)
	case "system.environment":
		if c != nil && c.gateway {
			return s.remoteEnvironment(ctx)
		}
		return s.environmentCall(ctx, params)
	case "system.installAgentCli":
		return s.installAgentCLI(ctx, params)
	case "system.agentCliStatus", "system.upgradeAgentCli", "system.cancelAgentCliUpgrade":
		return s.agentCLICall(ctx, method, params)
	case "git.openProject":
		return s.openGitProject(ctx, params)
	case "git.status":
		return s.gitStatusCall(ctx, params)
	case "git.favorite":
		return s.favoriteGitBranch(ctx, params)
	case "git.history", "git.detail", "git.containing", "git.diff", "git.workingDiff", "git.compare":
		return s.gitHistoryCall(ctx, method, params)
	case "git.execute":
		return s.gitExecuteCall(s.ctx, params)
	case "git.outgoing":
		return s.gitOutgoingCall(ctx, params)
	case "git.commitMessage":
		return s.gitCommitMessageCall(ctx, params)
	case "conversations.branches", "conversations.branchOptions":
		return s.conversationGitCall(ctx, method, params)
	case "conversations.switchBranch", "conversations.createBranch", "conversations.commit", "conversations.commitPush", "conversations.push":
		return s.conversationGitCall(s.ctx, method, params)
	case "support.starStatus", "support.star":
		return s.projectStarCall(ctx, method, params)
	case "pullRequests.list", "pullRequests.listAll", "pullRequests.unlink", "pullRequests.baseBranches", "pullRequests.check", "pullRequests.draft":
		return s.pullRequestCall(ctx, method, params)
	case "pullRequests.create", "pullRequests.refresh", "pullRequests.merge", "pullRequests.handoff":
		return s.pullRequestCall(s.ctx, method, params)
	case "pullRequests.watch":
		return s.watchPullRequests(ctx, c, params)
	case "pullRequests.agentCreate":
		return s.agentCreatePullRequest(ctx, c, params)
	case "worktrees.list":
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
		return s.listManagedWorktrees(ctx)
	case "worktrees.clean":
		return s.cleanWorktreesCall(params)
	case "files.resolve", "files.read", "files.list", "files.write":
		return s.fileCall(ctx, method, params)
	case "visualizations.read":
		return s.visualizationCall(ctx, params)
	case "browser.sites", "browser.forgetSite":
		return s.browserSiteCall(ctx, method, params)
	case "bookmarks.list", "bookmarks.add", "bookmarks.delete", "bookmarks.import":
		return s.bookmarkCall(ctx, method, params)
	case "browserHistory.search", "browserHistory.delete", "browserHistory.clear":
		return s.browserHistoryCall(ctx, method, params)
	case "browser.status", "browser.watch", "browser.unwatch", "browser.watchAll", "browser.unwatchAll",
		"browser.tabs", "browser.switchTab", "browser.open", "browser.newTab", "browser.close", "browser.closeTab", "browser.shareTab",
		"browser.navigate", "browser.userNavigate", "browser.setViewport", "browser.userViewport", "browser.handBack",
		"browser.snapshot", "browser.screenshot", "browser.userScreenshot", "browser.click", "browser.type", "browser.press",
		"browser.hover", "browser.scroll", "browser.select", "browser.wait", "browser.console", "browser.userConsole", "browser.upload",
		"browser.downloads", "browser.downloadAction", "browser.capture", "browser.cancelCapture", "browser.devtools":
		return s.browserCall(ctx, c, method, params)
	case "projects.findFile", "projects.searchFiles":
		return s.projectFileCall(ctx, method, params)
	case "pets.list", "pets.install", "pets.cancel", "pets.remove", "pets.read":
		return s.petCall(method, params)
	case "plugins.list", "plugins.install", "plugins.update", "plugins.setEnabled", "plugins.rollback", "plugins.uninstall", "plugins.pageFiles", "plugins.pageCall",
		"plugins.recommended", "plugins.installRecommended", "plugins.githubPackages":
		return s.pluginCall(ctx, c, method, params)
	case "pluginTools.list", "pluginTools.call":
		return s.pluginToolCall(ctx, c, method, params)
	case "sources.toolScopes", "sources.setToolScopes":
		return s.sourceToolScopes(ctx, method, params)
	case "sources.list", "sources.saveSettings", "sources.login", "sources.answer", "sources.cancelLogin", "sources.disconnect",
		"sources.inbox", "sources.refresh", "sources.dismiss", "sources.restore", "sources.issue", "sources.issueComments",
		"sources.import", "sources.resync":
		return s.sourceCall(ctx, c, method, params)
	case "sources.updateSummaries", "sources.updates", "sources.refreshUpdates", "sources.setWatching", "sources.markUpdatesSeen", "sources.sendUpdates":
		return s.sourceUpdatesCall(ctx, method, params)
	case "sources.investigate", "sources.retryInvestigation":
		return s.investigationCall(ctx, method, params)
	case "sources.saveAutoInvestigation", "sources.autoInvestigations", "sources.retryAutoInvestigation", "sources.cancelAutoInvestigation":
		return s.automaticInvestigationCall(ctx, method, params)
	case "attachments.stat", "attachments.read":
		return s.readAttachment(method, params)
	case "conversations.chatImage":
		return s.chatImage(ctx, params)
	case "attachments.usage", "attachments.sweep":
		return s.attachmentStorage(ctx, method, params)
	case "attachments.begin", "attachments.append", "attachments.commit", "attachments.commitText":
		return s.uploadAttachment(ctx, c, method, params)
	case "conversations.create":
		return s.createFreeChat(s.ctx, params)
	case "sessionImports.list", "sessionImports.import":
		return s.sessionImportCall(ctx, method, params)
	case "conversations.continue":
		return s.continueFreeChat(s.ctx, params)
	case "conversations.setAdditionalProjects":
		return s.setAdditionalProjects(s.ctx, params)
	case "conversations.releaseIdle":
		if _, err := object(params); err != nil {
			return nil, invalid("expected conversation release parameters")
		}
		return map[string]int{"released": s.releaseIdleChats(s.ctx, 0)}, nil
	case "conversations.setUsageLimitAutoContinue", "conversations.retryUsageLimit":
		return s.usageLimitCall(ctx, method, params)
	case "conversations.chatCatalog":
		return s.chatCatalogCall(ctx, params)
	case "conversations.chatCatalogProblem":
		return s.chatCatalogProblemCall(params)
	case "conversations.messages", "conversations.search":
		return s.conversationHistoryCall(ctx, c, method, params)
	case "conversations.changes", "conversations.diff":
		return s.conversationChangesCall(ctx, method, params)
	case "discussions.post", "discussions.newTopic", "discussions.control", "discussions.rename", "discussions.setPinned",
		"discussions.setArchived", "discussions.delete", "discussions.addMember", "discussions.removeMember", "discussions.setProjects":
		return s.discussionWriteCall(s.ctx, method, params)
	case "discussions.create":
		return s.createDiscussion(ctx, params)
	case "discussions.suggestMembers":
		return s.suggestDiscussionMembers(ctx, params)
	case "discussions.suggestFormat":
		return s.suggestDiscussionFormat(ctx, params)
	case "discussions.list", "discussions.get", "discussions.posts":
		return s.discussionHistoryCall(ctx, method, params)
	case "conversations.get", "conversations.configuration", "conversations.helper", "conversations.delete", "conversations.rename", "conversations.setPinned", "conversations.setArchived", "conversations.stages", "conversations.watchChat", "conversations.unwatchChat",
		"conversations.chatItems", "conversations.setOption", "conversations.send", "conversations.retryTurn", "conversations.cancelQueued", "conversations.sendQueued", "conversations.interrupt", "conversations.stopBackground", "conversations.respond", "conversations.stop", "conversations.handoff", "conversations.fork":
		return s.conversationCall(ctx, c, method, params)
	default:
		return nil, &protocol.RPCError{Code: -32601, Message: "unknown method " + method}
	}
}

func (s *Server) recordsCall(ctx context.Context, c *client, method string, params json.RawMessage) (any, error) {
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = json.RawMessage("{}")
	}
	raw, err := object(params)
	if err != nil {
		switch method {
		case "system.hello", "tasks.list", "tasks.get", "tasks.create", "tasks.update", "tasks.startOptions", "tasks.branches",
			"tasks.move", "tasks.cancel", "tasks.reopen", "tasks.delete",
			"projects.recent", "repos.recent", "projects.branches", "projects.forget", "repos.forget":
			var issues taskParamIssues
			issues.wrongType(params, "object", []any{})
			return nil, issues.err()
		}
		return nil, invalid("expected an object")
	}

	switch method {
	case "system.hello":
		return s.systemHello(ctx, c, raw)
	case "projects.branches":
		var issues taskParamIssues
		path := issues.text(raw["path"], []any{"path"}, 1, 0, true)
		if err := issues.err(); err != nil {
			return nil, err
		}
		return s.readProjectBranchOptions(ctx, *path, "")
	case "projects.recent", "repos.recent":
		return s.db.RecentProjects(ctx)
	case "projects.forget", "repos.forget":
		var issues taskParamIssues
		value := issues.text(raw["path"], []any{"path"}, 1, 0, false)
		if err := issues.err(); err != nil {
			return nil, err
		}
		path, err := resolveRepoPath(*value, s.home)
		if err != nil {
			return nil, err
		}
		return terminalOK, s.db.ForgetProject(ctx, path)
	case "conversations.list":
		var filter store.ConversationFilter
		if err := json.Unmarshal(params, &filter); err != nil {
			return nil, invalid("invalid conversation filters")
		}
		conversations, err := s.listConversations(ctx, filter)
		if c != nil && c.gateway {
			conversations = slices.DeleteFunc(conversations, func(conversation store.Conversation) bool {
				return !mobileVisibleConversation(conversation)
			})
		}
		return conversations, err
	case "tasks.list":
		tasks, err := s.taskCall(ctx, method, raw)
		if c != nil && c.gateway && err == nil {
			tasks = slices.DeleteFunc(tasks.([]protocol.Task), func(task protocol.Task) bool { return !mobileVisibleTask(task) })
		}
		return tasks, err
	default:
		return s.taskCall(ctx, method, raw)
	}
}
