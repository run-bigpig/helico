package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

type chatQueued struct {
	Ref        string            `json:"ref"`
	Text       string            `json:"text"`
	Images     []chatImage       `json:"images"`
	References []json.RawMessage `json:"references,omitempty"`
	Held       bool              `json:"held"`
}

func (c *chatDriver) canSteer() bool {
	if c.acp != nil {
		return false
	}
	return c.turnRef != "" && (c.claude != nil || c.turnID != "") && !c.locked
}

func (c *chatDriver) setDeliveryState(state chatItem) {
	queue := make([]chatQueued, 0, len(c.queue))
	for _, entry := range c.queue {
		if c.agent != "dsh" || !strings.HasPrefix(entry.Ref, dshJobNoticePrefix) {
			queue = append(queue, entry)
		}
	}
	state["queue"], state["queued"], state["steerable"] = queue, nil, c.canSteer()
	if len(queue) != 0 {
		first := queue[0]
		queued := map[string]any{"text": first.Text, "held": first.Held, "images": first.Images}
		if len(first.References) != 0 {
			queued["references"] = first.References
		}
		state["queued"] = queued
	}
}

func (c *chatDriver) applyQueueRecord(record chatRecord) {
	switch {
	case record.Text != nil && record.Ref != "":
		c.enqueue(chatQueued{Ref: record.Ref, Text: *record.Text, Images: record.Images, References: record.References, Held: record.Held})
	case record.Release && record.Ref != "":
		for i := range c.queue {
			if c.queue[i].Ref == record.Ref && c.queue[i].Held {
				c.queue[i].Held = false
				c.queueVersion++
				break
			}
		}
	default:
		c.dropQueued(record.Ref)
	}
}

func (c *chatDriver) enqueue(entry chatQueued) {
	c.dropQueued(entry.Ref)
	if entry.Images == nil {
		entry.Images = []chatImage{}
	}
	c.queue = append(c.queue, entry)
	c.queueVersion++
}

func (c *chatDriver) dropQueued(ref string) {
	oldSize := len(c.queue)
	c.queue = slices.DeleteFunc(c.queue, func(entry chatQueued) bool { return ref == "" || entry.Ref == ref })
	if oldSize != len(c.queue) {
		c.queueVersion++
	}
}

func (c *chatDriver) recordUserMessage(entry chatQueued, at int64, references []json.RawMessage) chatItem {
	c.resumeHistory = ""
	if entry.Images == nil {
		entry.Images = []chatImage{}
	}
	text := entry.Text
	if c.handoff != nil && c.handoff.Ref == entry.Ref {
		text = handoffUserNote(text)
		c.handoff = nil
	}
	c.messages = append(c.messages, chatMessage{"user", text, "chat:" + entry.Ref + ":user", false, at})
	item := chatItem{"kind": "user", "text": entry.Text, "images": entry.Images}
	if len(references) != 0 {
		item["references"] = references
	}
	return c.put("u:"+entry.Ref, at, item)
}

func (c *chatDriver) finishSteering(id string, failure *jsonrpc.Error, at int64) []chatItem {
	entry, found := c.steering[id]
	if !found {
		return nil
	}
	delete(c.steering, id)
	if failure == nil {
		c.dropQueued(entry.Ref)
		return []chatItem{c.recordUserMessage(entry, at, entry.References)}
	}
	c.enqueue(entry)
	why := failure.Message
	if strings.Contains(strings.ToLower(why), "no active turn") {
		why = "这一轮刚好结束了"
	}
	return []chatItem{c.put("steer-error:"+entry.Ref, at, chatItem{
		"kind": "notice", "level": "info", "text": "没能插进正在进行的这一轮（" + why + "），已排到回合结束后发送",
	})}
}

// Call the delivery methods with stage.mu held.
func (s *Server) sendChatMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation, input conversationInput) error {
	if stage.exited || stage.stopping {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	if stage.starting || !stage.chat.ready() {
		return protocol.Reject("chat-starting", "the agent is still starting")
	}
	var projects []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	releaseGit, err := s.admitGitAgent(ctx, projects...)
	if err != nil {
		return err
	}
	defer releaseGit()
	if input.Ref == "" {
		input.Ref = uuid.NewString()
	}
	if stage.chat.items["u:"+input.Ref] != nil || slices.ContainsFunc(stage.chat.queue, func(entry chatQueued) bool { return entry.Ref == input.Ref }) {
		return nil
	}
	for _, entry := range stage.chat.steering {
		if entry.Ref == input.Ref {
			return nil
		}
	}
	input, branchRecord, err := s.addGitBranchNote(ctx, conversation.ID, input)
	if err != nil {
		return err
	}
	if err := s.deliverChatMessage(ctx, conn, stage, conversation, input); err != nil {
		return err
	}
	if branchRecord != "" {
		return s.db.ClearConversationGitBranches(ctx, conversation.ID, branchRecord)
	}
	return nil
}

func (s *Server) deliverChatMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation, input conversationInput) error {
	if stage.activity() == "idle" || stage.chat.pi != nil && !stage.optionChanging &&
		stage.chat.turnRef == "" && len(stage.chat.pendingIDs(false)) == 0 {
		return s.sendReferencedTurn(ctx, conn, stage, conversation, input.Text, input.Ref, input.References, input.Images...)
	}
	if input.Steer {
		return s.steerChatMessage(ctx, conn, stage, input.Text, input.Ref, input.Images, input.References)
	}
	if input.Queue {
		images, err := s.chatImagesForAgent(stage.chat.agent, input.Images)
		if err != nil {
			return err
		}
		if err := s.recordChatQueue(ctx, stage, chatRecord{Text: &input.Text, Ref: input.Ref, Images: images, References: input.References}); err != nil {
			return err
		}
		return s.pumpChatQueue(ctx, conn, stage)
	}
	return s.sendReferencedTurn(ctx, conn, stage, conversation, input.Text, input.Ref, input.References, input.Images...)
}

func (s *Server) steerChatMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, text, ref string, ids []string, references []json.RawMessage) error {
	if stage.chat.claude != nil && stage.chat.canSteer() {
		return s.sendClaudeMessage(ctx, conn, stage, text, ref, ids, references)
	}
	if stage.chat.turnID == "" {
		return protocol.Reject("chat-starting", "the turn has not started yet")
	}
	if !stage.chat.canSteer() {
		return protocol.Reject("chat-no-steer", "this turn takes no message into it")
	}
	input, images, err := s.codexTurnInput(text, ids)
	if err != nil {
		return err
	}
	frame := jsonrpc.Request(fmt.Sprintf("helico-steer-%d", stage.chat.steers+1), "turn/steer", map[string]any{
		"threadId": stage.chat.threadID, "input": input, "expectedTurnId": stage.chat.turnID,
	})
	return s.sendChatFrame(ctx, conn, stage, encodeJSON(frame), nil, ref, images, references)
}

func (s *Server) recordChatQueue(ctx context.Context, stage *chatSession, record chatRecord) error {
	record.Dir, record.At = "queue", time.Now().UnixMilli()
	if err := appendChatRecords(stage.logPath, []chatRecord{record}); err != nil {
		return err
	}
	return s.applyChatRecords(ctx, stage, []chatRecord{record})
}

func (s *Server) pumpChatQueue(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.starting || stage.stopping || stage.exited || stage.optionChanging || stage.chat.locked || stage.chat.turnRef != "" || len(stage.chat.pendingIDs(false)) != 0 {
		return nil
	}
	for {
		index := slices.IndexFunc(stage.chat.queue, func(entry chatQueued) bool { return !entry.Held })
		if index < 0 {
			return nil
		}
		entry := stage.chat.queue[index]
		ids := entry.imageIDs()
		if len(ids) != 0 {
			if _, err := s.chatImagesForAgent(stage.chat.agent, ids); err != nil {
				now := time.Now().UnixMilli()
				records := []chatRecord{
					{Dir: "queue", At: now, Ref: entry.Ref},
					{Dir: "item", At: now, Item: chatItem{"id": "queue-error:" + entry.Ref, "kind": "notice", "stageId": stage.chat.stageID,
						"revision": 1, "at": now, "level": "error", "text": "排队的消息没能发出：" + err.Error()}},
				}
				if err := appendChatRecords(stage.logPath, records); err != nil {
					return err
				}
				if err := s.applyChatRecords(ctx, stage, records); err != nil {
					return err
				}
				continue
			}
		}
		conversation, err := s.db.Conversation(ctx, stage.conversationID)
		if err != nil {
			return err
		}
		err = s.sendReferencedTurn(ctx, conn, stage, conversation, entry.Text, entry.Ref, entry.References, ids...)
		if len(ids) != 0 && strings.HasPrefix(entry.Ref, discussionRefPrefix) && discussionMaterialFallback(err) && ctx.Err() == nil {
			return s.sendReferencedTurn(ctx, conn, stage, conversation, entry.Text+discussionImageFallbackNote, entry.Ref, entry.References)
		}
		return err
	}
}

func (entry chatQueued) imageIDs() []string {
	ids := make([]string, 0, len(entry.Images))
	for _, image := range entry.Images {
		ids = append(ids, image.ID)
	}
	return ids
}

func (s *Server) sendQueuedChat(ctx context.Context, conn *daemon.Client, stage *chatSession, conversation store.Conversation, input conversationInput) error {
	if stage.exited || stage.stopping {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	var projects []string
	_ = json.Unmarshal(conversation.ProjectPaths, &projects)
	releaseGit, err := s.admitGitAgent(ctx, projects...)
	if err != nil {
		return err
	}
	defer releaseGit()
	index := slices.IndexFunc(stage.chat.queue, func(entry chatQueued) bool {
		return !strings.HasPrefix(entry.Ref, dshJobNoticePrefix) && (input.Ref == "" || entry.Ref == input.Ref)
	})
	if index < 0 {
		return protocol.Reject("chat-nothing-queued", "no message is waiting")
	}
	entry := stage.chat.queue[index]
	if !input.Now {
		if err := s.recordChatQueue(ctx, stage, chatRecord{Ref: entry.Ref, Release: true}); err != nil {
			return err
		}
		return s.pumpChatQueue(ctx, conn, stage)
	}
	if stage.activity() == "idle" {
		return s.sendReferencedTurn(ctx, conn, stage, conversation, entry.Text, entry.Ref, entry.References, entry.imageIDs()...)
	}
	if !stage.chat.canSteer() {
		return protocol.Reject("chat-no-steer", "the agent takes no message into a running turn")
	}
	return s.steerChatMessage(ctx, conn, stage, entry.Text, entry.Ref, entry.imageIDs(), entry.References)
}
