package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) retryCursorTurn(ctx context.Context, conversation store.Conversation, input conversationInput) error {
	if len(input.StageID) != 36 || uuid.Validate(input.StageID) != nil || input.ItemID == "" || textLength(input.ItemID) > 300 {
		return invalid("stageId must be a UUID and itemId must contain 1–300 characters")
	}
	if conversation.Agent != "cursor" {
		return protocol.Reject("chat-option-invalid", conversation.Agent+" turns cannot reconnect this way")
	}
	if conversation.DiscussionID != nil {
		archived, err := s.db.DiscussionArchived(ctx, *conversation.DiscussionID)
		if err != nil {
			return err
		}
		if archived {
			return protocol.Reject("discussion-archived", "take the group chat out of the archive first")
		}
	}
	release, err := s.lockConversationLaunches([]string{conversation.ID})
	if err != nil {
		return err
	}
	defer release()
	var readable []string
	if conversation.TaskID != nil {
		task, done, err := s.beginTaskOperation(ctx, *conversation.TaskID, "run-in-progress")
		if err != nil {
			return err
		}
		defer done()
		if task.Status == protocol.Abandoned {
			return protocol.Reject("abandoned", "abandoned")
		}
		_, _, readable = s.taskImageContext(task)
	}
	if conversation.AutoInvestigationID != nil {
		if err := s.automatic.TakeOver(ctx, conversation.ID); err != nil {
			return err
		}
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	stages, err := s.db.Stages(ctx, conversation.ID)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(stages, func(stage store.ConversationStage) bool { return stage.ID == input.StageID })
	if index < 0 {
		return protocol.Reject("stage-not-found", "no chat stage "+input.StageID)
	}
	persisted := stages[index]
	items, err := s.stageChatItems(ctx, persisted)
	if err != nil {
		return err
	}
	notice := cursorItem(items, input.ItemID)
	action := retryAction(notice)
	if action == nil || persisted.Agent != "cursor" {
		return protocol.Reject("chat-item-not-found", "no retry action "+input.ItemID)
	}
	user := cursorItem(items, action.UserItemID)
	if user["kind"] != "user" {
		return protocol.Reject("chat-item-not-found", "the message to retry is no longer available")
	}
	var message struct {
		Text       string
		Images     []chatImage
		References []json.RawMessage
	}
	if err := json.Unmarshal(encodeJSON(user), &message); err != nil {
		return err
	}
	ref := uuid.NewSHA1(uuid.MustParse(persisted.ID), []byte(input.ItemID)).String()
	delivered := false
	for _, stage := range stages[index+1:] {
		err := visitChatLog(s.chatLog(conversation.ID, stage.ID), func(record chatRecord) {
			delivered = delivered || record.Dir == "out" && record.Ref == ref
		})
		if err != nil {
			return err
		}
		if delivered {
			break
		}
	}
	if !delivered {
		conversation, err = s.db.Conversation(ctx, conversation.ID)
		if err != nil {
			return err
		}
		if conversation.Agent != "cursor" {
			return protocol.Reject("chat-option-invalid", conversation.Agent+" turns cannot reconnect this way")
		}
		if conversation.SessionID != nil {
			value, attached := s.chatSessions.Load(*conversation.SessionID)
			if !attached {
				return protocol.Reject("chat-not-running", "chat-not-running")
			}
			if err := s.stopCursorForRetry(ctx, conn, value.(*chatSession), persisted.ID, action); err != nil {
				return err
			}
		}
		images := chatQueued{Images: message.Images}
		input := conversationInput{Text: message.Text, Ref: ref, Images: images.imageIDs(), References: message.References}
		if err := s.launchCursorRetry(ctx, conn, conversation, input, action.UserItemID, readable); err != nil {
			return err
		}
	}
	level, _ := notice["level"].(string)
	message.Text = "已重新连接 Cursor，并重新发送这条消息。"
	note := chatRecord{Dir: "note", ID: input.ItemID, At: time.Now().UnixMilli(), Level: level, Text: &message.Text}
	if err := appendChatRecords(s.chatLog(conversation.ID, persisted.ID), []chatRecord{note}); err != nil {
		return err
	}
	chat, err := s.stageChatItems(ctx, persisted)
	if err != nil {
		return err
	}
	if updated := cursorItem(chat, note.ID); updated != nil {
		s.broadcastChatItems(conversation.ID, []chatItem{updated})
	}
	return nil
}

func cursorItem(items []chatItem, id string) chatItem {
	for _, item := range items {
		if item["id"] == id {
			return item
		}
	}
	return nil
}

func (s *Server) stopCursorForRetry(ctx context.Context, conn *daemon.Client, stage *chatSession, stageID string, action *chatRetryAction) error {
	stage.mu.Lock()
	watch := stage.chat.acp.cursorWatch
	switch {
	case stage.exited:
		stage.mu.Unlock()
		return nil
	case stage.stopping:
		stage.mu.Unlock()
		select {
		case <-stage.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Second):
			return protocol.Reject("chat-busy", "the agent is still stopping")
		}
	case action.Stop && stage.chat.stageID == stageID && watch != nil &&
		watch.firstAt == nil && action.UserItemID == "u:"+watch.ref:
		if err := s.cancelACPForStop(ctx, conn, stage); err != nil {
			stage.mu.Unlock()
			return err
		}
		stage.stopping = true
		s.armCursorDeadline(stage)
		stage.mu.Unlock()
		return s.awaitACPStop(stage)
	default:
		stage.mu.Unlock()
		_, err := s.stopChatWithPolicy(ctx, conn, stage, stopIdleChat)
		return err
	}
}

func (s *Server) launchCursorRetry(ctx context.Context, conn *daemon.Client, conversation store.Conversation, input conversationInput, userItem string, readable []string) error {
	var projects, references []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	_ = json.Unmarshal(conversation.ReferencePaths, &references)
	var additional []string
	if len(projects) > 1 {
		additional = projects[1:]
	}
	ws := taskWorkspace{CWD: conversation.WorkspacePath, ExtraDirs: additional, ReferenceDirs: references}
	launch := store.ChatLaunch{
		ConversationID: conversation.ID, Agent: conversation.Agent, TaskID: conversation.TaskID,
		Title: conversation.Title, TitleLocked: conversation.TitleLocked, Managed: conversation.ManagedWorkspace,
		PlanOnly: conversation.PlanOnly, CWD: ws.CWD, Projects: projects, References: references,
		Readable: readable, ChatOptions: conversation.StoredChatOptions, Profile: conversation.Profile,
		WorkspaceReadOnly: conversation.WorkspaceReadOnly, HelperOf: conversation.HelperOf,
	}
	options := resumedChatOptions(conversation, launch.PlanOnly, conversation.AllowBypass)
	stage, err := s.resumeConversationStage(ctx, conn, conversation, launch, ws, options, conversation.AllowBypass, userItem)
	if err != nil {
		return err
	}
	stage.mu.Lock()
	stage.starting = false
	err = s.sendChatMessage(ctx, conn, stage, conversation, input)
	stage.mu.Unlock()
	s.broadcastConversation(ctx, conversation.ID)
	return err
}

func (s *Server) cursorRetryHistory(ctx context.Context, id string, stages []store.ConversationStage, missing *string, userItem string) ([]store.ChatMessage, error) {
	messages, err := s.db.ChatHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	lost := make(map[string]bool)
	if missing != nil {
		for _, stage := range stages {
			if sameText(stage.ProviderSessionID, missing) {
				lost[stage.ID] = true
			}
		}
		if slices.ContainsFunc(messages, func(message store.ChatMessage) bool { return message.Role == "assistant" && lost[message.StageID] }) {
			clear(lost)
		}
	}
	userKey := "chat:" + strings.TrimPrefix(userItem, "u:") + ":user"
	return slices.DeleteFunc(messages, func(message store.ChatMessage) bool {
		return lost[message.StageID] || message.EventKey == userKey
	}), nil
}
