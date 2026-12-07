package core

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

type forkPoint struct {
	stage  *store.ConversationStage
	at     string
	latest bool
}

type nativeChatFork struct {
	at       string
	claudeID string
	account  string
}

func normalizeForkAccount(account string) string {
	if account == "default" {
		return ""
	}
	return account
}

func forkItemBoundary(items []chatItem, itemID string) (end int, before bool, turn chatItem, err error) {
	index := slices.IndexFunc(items, func(item chatItem) bool { return item["id"] == itemID })
	if index < 0 {
		return 0, false, nil, protocol.Reject("chat-item-not-found", "no chat item "+itemID)
	}
	if items[index]["kind"] == "user" {
		return index, true, lastForkTurn(items[:index]), nil
	}
	for index < len(items) {
		if items[index]["kind"] == "turn" {
			return index + 1, false, items[index], nil
		}
		index++
	}
	return 0, false, nil, protocol.Reject("fork-turn-running", "this turn has not ended yet")
}

func lastForkTurn(items []chatItem) chatItem {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i]["kind"] == "turn" {
			return items[i]
		}
	}
	return nil
}

func containsForkUser(items []chatItem) bool {
	return slices.ContainsFunc(items, func(item chatItem) bool { return item["kind"] == "user" })
}

func (s *Server) forkHistory(ctx context.Context, source store.Conversation, input conversationInput) (
	[]store.ConversationStage, [][]chatItem, forkPoint, error,
) {
	stages, err := s.db.Stages(ctx, source.ID)
	if err != nil {
		return nil, nil, forkPoint{}, err
	}
	cut := slices.IndexFunc(stages, func(stage store.ConversationStage) bool { return stage.ID == input.StageID })
	if cut < 0 {
		return nil, nil, forkPoint{}, protocol.Reject("stage-not-found", "no chat stage "+input.StageID)
	}
	items, err := s.stageChatItems(ctx, stages[cut])
	if err != nil {
		return nil, nil, forkPoint{}, err
	}
	end, before, turn, err := forkItemBoundary(items, input.ItemID)
	if err != nil {
		return nil, nil, forkPoint{}, err
	}
	history := make([][]chatItem, cut+1)
	history[cut] = items[:end]
	boundary := input.ItemID
	if !before {
		boundary, _ = turn["id"].(string)
	}
	history[cut], err = s.forkReplayBoundary(stages[cut], boundary, before, history[cut])
	if err != nil {
		return nil, nil, forkPoint{}, err
	}
	point := forkPoint{}
	if turn != nil {
		point.stage = &stages[cut]
	}
	for i := cut - 1; i >= 0; i-- {
		history[i], err = s.stageChatItems(ctx, stages[i])
		if err != nil {
			return nil, nil, forkPoint{}, err
		}
		if turn == nil {
			if turn = lastForkTurn(history[i]); turn != nil {
				point.stage = &stages[i]
			}
		}
	}
	switch ref := turn["providerRef"].(type) {
	case string:
		point.at = ref
	case *string:
		point.at = derefText(ref)
	}
	point.latest = !before && point.stage != nil && point.stage.ProviderSessionID != nil && !containsForkUser(items[end:])
	if point.latest {
		for _, stage := range stages[cut+1:] {
			if !sameText(stage.ProviderSessionID, point.stage.ProviderSessionID) {
				continue
			}
			later, err := s.stageChatItems(ctx, stage)
			if err != nil {
				return nil, nil, forkPoint{}, err
			}
			if containsForkUser(later) {
				point.latest = false
				break
			}
		}
	}
	return stages[:cut+1], history, point, nil
}

func (s *Server) forkReplayBoundary(stage store.ConversationStage, boundary string, before bool, fallback []chatItem) ([]chatItem, error) {
	chat := newChatDriver(stage.Agent, stage.ID)
	chat.providerModels = modelProviderCatalog(stage.Agent, stage.ProviderRoute)
	chat.offeredModes = chatPermissionModes(stage.Agent, stage.PlanOnly, false, false)
	var kept []chatItem
	found := false
	err := visitChatLog(s.chatLog(stage.ConversationID, stage.ID), func(record chatRecord) {
		if found {
			return
		}
		// A user event carries the ref in its outgoing record, or the item ID in a snapshot.
		if before && (record.Ref != "" && "u:"+record.Ref == boundary && record.Dir == "out" || record.Item["id"] == boundary) {
			kept, found = chat.page(), true
			return
		}
		chat.apply(record)
		if !before && chat.items[boundary] != nil {
			kept, found = chat.page(), true
			if index := slices.IndexFunc(kept, func(item chatItem) bool { return item["id"] == boundary }); index >= 0 {
				kept = kept[:index+1]
			}
		}
	})
	if !found {
		kept = fallback
	}
	return kept, err
}

func (s *Server) copyForkHistory(ctx context.Context, id string, source store.Conversation, agent string,
	stages []store.ConversationStage, history [][]chatItem) error {
	copied := make([]store.ForkedStage, 0, len(stages))
	saved := false
	defer func() {
		if !saved {
			_ = os.RemoveAll(filepath.Join(s.dataHome, "sessions", id, "stages"))
		}
	}()
	for i, stage := range stages {
		messages, err := s.db.StageChatHistory(ctx, stage.ID)
		if err != nil {
			return err
		}
		stage.ID = uuid.NewString()
		records, messages := forkStageRecords(stage.ID, history[i], messages)
		ended := stage.StartedAt
		for _, record := range records {
			ended = max(ended, record.At)
		}
		stage.EndedAt = &ended
		records = append(records, chatRecord{Dir: "exit", At: ended})
		if err := appendChatRecords(s.chatLog(id, stage.ID), records); err != nil {
			return err
		}
		copied = append(copied, store.ForkedStage{ConversationStage: stage, Messages: messages})
	}
	err := s.db.CreateConversationFork(ctx, id, agent, source, copied)
	saved = err == nil
	return err
}

func forkStageRecords(id string, items []chatItem, messages []store.ChatMessage) ([]chatRecord, []store.ChatMessage) {
	refs := make(map[string]bool)
	legacy := make(map[string]string)
	for _, message := range messages {
		if message.Role == "user" {
			legacy["history-"+strconv.FormatInt(message.Sequence, 10)] = importedMessageRef(message)
		}
	}
	records := make([]chatRecord, 0, len(items)+1)
	for _, item := range items {
		if item["kind"] == "state" {
			continue
		}
		item := maps.Clone(item)
		item["stageId"] = id
		if item["kind"] == "user" {
			itemID, _ := item["id"].(string)
			if ref, ok := strings.CutPrefix(itemID, "u:"); ok {
				if original := legacy[ref]; original != "" {
					ref = original
					item["id"] = "u:" + ref
				}
				refs[ref] = true
			}
		}
		var at int64
		switch value := item["at"].(type) {
		case int64:
			at = value
		case float64:
			at = int64(value)
		}
		records = append(records, chatRecord{Dir: "item", At: at, Item: item})
	}
	messages = slices.DeleteFunc(messages, func(message store.ChatMessage) bool {
		return !refs[importedMessageRef(message)]
	})
	return records, messages
}

func (s *Server) forkConversation(ctx context.Context, source store.Conversation, input conversationInput) (store.Conversation, error) {
	switch {
	case len(input.StageID) != 36 || uuid.Validate(input.StageID) != nil || input.ItemID == "":
		return store.Conversation{}, invalid("stageId must be a UUID and itemId must be nonempty")
	case source.TaskID != nil:
		return store.Conversation{}, protocol.Reject("task-conversation", "this conversation runs a task")
	case source.HelperOf != nil:
		return store.Conversation{}, invalid("小助手不能 fork")
	case source.SquadRunID != nil || source.ParentConversationID != nil:
		return store.Conversation{}, protocol.Reject("squad-managed", "squad-managed")
	}
	stages, items, point, err := s.forkHistory(ctx, source, input)
	if err != nil {
		return store.Conversation{}, err
	}
	agent := source.Agent
	if point.stage != nil {
		agent = point.stage.Agent
	}
	if !supportedChatAgent(agent) {
		return store.Conversation{}, protocol.Reject("agent-unavailable", agent+" chat is unavailable")
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return store.Conversation{}, err
	}
	capacity, err := s.agentCallCapacity(ctx, agent, "")
	if err != nil {
		return store.Conversation{}, err
	}
	if !capacity {
		return store.Conversation{}, protocol.Reject("agent-capacity", "智能体并发数已达上限")
	}
	if err := s.guardAgentCallConversation(ctx, source, "conversations.continue"); err != nil {
		return store.Conversation{}, err
	}
	id := uuid.NewString()
	s.chatLaunching.Store(id, struct{}{})
	defer func() {
		s.chatLaunching.Delete(id)
		s.broadcastConversation(ctx, id)
	}()
	if err := s.copyForkHistory(ctx, id, source, agent, stages, items); err != nil {
		return store.Conversation{}, err
	}
	s.broadcastConversation(ctx, id)
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return conversation, err
	}
	var projects, references []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	_ = json.Unmarshal(conversation.ReferencePaths, &references)
	ws := taskWorkspace{CWD: conversation.WorkspacePath, ReferenceDirs: references}
	if len(projects) > 1 {
		ws.ExtraDirs = projects[1:]
	}
	launch := store.ChatLaunch{
		ConversationID: id, Agent: agent, Title: conversation.Title, TitleLocked: true,
		Managed: conversation.ManagedWorkspace, CWD: ws.CWD, Projects: projects, References: references,
		ChatOptions: conversation.StoredChatOptions, ModelProvider: conversation.ModelProvider, WorkspaceReadOnly: conversation.WorkspaceReadOnly,
	}
	options := resumedChatOptions(conversation, false, conversation.AllowBypass)
	options.ModelProvider = conversation.ModelProvider
	options = s.resolveDefaultModel(agent, options)
	options.provider, _, err = s.providerForConversation(ctx, conversation)
	if err != nil {
		return conversation, err
	}
	var stage *chatSession
	if point.stage != nil && point.stage.ProviderSessionID != nil && sameModelProviderRoute(point.stage.ProviderRoute, options.provider) {
		switch agent {
		case "claude", "codex":
			if point.at != "" {
				options.fork = &nativeChatFork{at: point.at}
				if agent == "claude" {
					options.fork.claudeID = uuid.NewString()
				}
			}
		case "pi", "opencode", "codearts":
			if point.latest {
				options.fork = &nativeChatFork{}
			}
		}
	}
	if options.fork != nil {
		options.fork.account = derefText(point.stage.Account)
		stage, err = s.launchAgentChat(ctx, conn, launch, options, conversation.AllowBypass, point.stage.ProviderSessionID)
		if err != nil && !nativeChatSessionLost(err) {
			return conversation, err
		}
	}
	if stage == nil {
		stage, err = s.resumeConversationStage(ctx, conn, conversation, launch, ws, resumedChatOptions(conversation, false, conversation.AllowBypass),
			conversation.AllowBypass, "")
		if err != nil {
			return conversation, err
		}
	}
	stage.mu.Lock()
	stage.starting = false
	stage.mu.Unlock()
	conversation, err = s.db.Conversation(ctx, id)
	view := s.conversationView(conversation)
	view.Starting = false
	return view, err
}
