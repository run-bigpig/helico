package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

const discussionRefPrefix = "discussion:"

var discussionPositionMarks = regexp.MustCompile(`[*_` + "`" + `#>\s]`)

type discussionWork struct {
	mu      sync.Mutex
	active  sync.WaitGroup
	byGroup sync.Map
}

func (controller *discussionWork) wait() {
	controller.mu.Lock()
	controller.mu.Unlock()
	controller.active.Wait()
}

func (s *Server) forDiscussion(id string, action func() error) error {
	value, _ := s.discussionWork.byGroup.LoadOrStore(id, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	return action()
}

func (s *Server) runDiscussionWork(work func() error) {
	s.discussionWork.mu.Lock()
	defer s.discussionWork.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	s.discussionWork.active.Go(func() {
		if err := work(); err != nil && s.ctx.Err() == nil {
			log.Printf("Discussion: %v", err)
		}
	})
}

func (s *Server) wakeDiscussion(id string) {
	s.runDiscussionWork(func() error {
		return s.forDiscussion(id, func() error { return s.advanceDiscussion(s.ctx, id) })
	})
}

func (s *Server) announceDiscussion(ctx context.Context, id string) (store.Discussion, error) {
	discussions, err := s.db.Discussions(ctx, id)
	if err != nil {
		return store.Discussion{}, err
	}
	discussion := s.discussionView(ctx, discussions[0])
	s.broadcast("discussions.changed", map[string]any{"discussion": discussion})
	return discussion, nil
}

func (s *Server) announceDiscussionPosts(id string, posts []store.DiscussionPost) {
	s.broadcast("discussions.posts", map[string]any{"discussionId": id, "posts": posts})
}

func (s *Server) advanceDiscussion(ctx context.Context, id string) error {
	for ctx.Err() == nil {
		discussions, err := s.db.Discussions(ctx, id)
		if err != nil {
			return err
		}
		d := discussions[0]
		if d.ArchivedAt != nil {
			return nil
		}
		posts, err := s.db.DiscussionPosts(ctx, id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(posts, func(post store.DiscussionPost) bool { return post.State == "pending" }) {
			return nil
		}
		if d.State == "pausing" {
			return s.setDiscussionState(ctx, d, "paused", "")
		}
		if d.State != "running" {
			return nil
		}
		if d.Format != "roundtable" {
			dispatched, err := s.advanceDiscussionFormat(ctx, d, posts, false)
			if err != nil || !dispatched {
				return err
			}
			continue
		}
		if d.Step == nil {
			if err := s.launchDiscussionPosts(ctx, d, "round", d.Round+1, d.Members, posts); err != nil {
				return err
			}
			continue
		}
		if *d.Step == "summary" {
			for _, post := range slices.Backward(posts) {
				if post.Round == d.Round && post.Kind == "summary" {
					if post.State == "done" {
						return s.setDiscussionState(ctx, d, "done", "")
					}
					break
				}
			}
			return s.setDiscussionState(ctx, d, "paused", "主持人没能写出总结，讨论已暂停；可以继续以重试，或换个方式追问。")
		}
		dispatched, err := s.advanceRoundtable(ctx, d, posts)
		if err != nil || !dispatched {
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) setDiscussionState(ctx context.Context, d store.Discussion, state, notice string) error {
	if notice != "" {
		post, err := s.db.AddDiscussionPost(ctx, discussionNotice(d, notice))
		if err != nil {
			return err
		}
		s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
	}
	if err := s.db.UpdateDiscussionProgress(ctx, d.ID, state, d.Step, d.Round, d.LastRound); err != nil {
		return err
	}
	_, err := s.announceDiscussion(ctx, d.ID)
	return err
}

type discussionDispatch struct {
	member  store.DiscussionMember
	post    store.DiscussionPost
	text    string
	visible []store.DiscussionPost
	images  []string
}

func (s *Server) launchDiscussionPosts(ctx context.Context, d store.Discussion, step string, round int, members []store.DiscussionMember, history []store.DiscussionPost) error {
	kind := "rebuttal"
	if step == "round" && (round != d.Round || len(d.RoundRoster) == 0) {
		d.RoundRoster = make([]string, len(members))
		for i, member := range members {
			d.RoundRoster[i] = member.ID
		}
		if round != d.Round && (d.State == "done" || derefText(d.Step) == "summary" || d.Step == nil) {
			d.EndReason = nil
		}
		if len(members) != 0 && d.Meeting != nil && d.Meeting.Order == "sequential" && round > d.TopicStart+1 {
			members = members[:1]
		}
	}
	storeStep := step
	if step == "recap" {
		kind, storeStep = "recap", "round"
	} else if step == "summary" {
		kind = "summary"
	} else if round == d.TopicStart+1 {
		kind = "opening"
	}
	batch := make([]discussionDispatch, 0, len(members))
	for _, member := range members {
		post := newDiscussionTurn(d.ID, member.ID, kind, round)
		visible := discussionUnseen(d, member, kind, history)
		text := ""
		if kind == "recap" {
			text, visible = discussionRecapPrompt(d, member, round, history), nil
		} else {
			text = discussionRoundtablePrompt(d, member, post, visible, history)
		}
		first := kind != "recap" && !discussionHasResponded(member, history)
		batch = append(batch, discussionDispatch{member: member, post: post, text: text, visible: visible, images: discussionImages(d, first, visible)})
	}
	return s.dispatchDiscussionPosts(ctx, d, storeStep, round, batch)
}

func newDiscussionTurn(id, member, kind string, round int) store.DiscussionPost {
	return store.DiscussionPost{ID: uuid.NewString(), DiscussionID: id, Round: round,
		MemberID: &member, Kind: kind, State: "pending", Mentions: json.RawMessage("[]")}
}

func (s *Server) dispatchDiscussionPosts(ctx context.Context, d store.Discussion, step string, round int, batch []discussionDispatch) error {
	posts := make([]store.DiscussionPost, 0, len(batch))
	for _, job := range batch {
		posts = append(posts, job.post)
	}
	if err := s.db.StartDiscussionPosts(ctx, d, step, round, posts); err != nil {
		return err
	}
	s.announceDiscussionPosts(d.ID, posts)
	if _, err := s.announceDiscussion(ctx, d.ID); err != nil {
		return err
	}
	var running sync.WaitGroup
	for _, job := range batch {
		running.Go(func() { s.deliverDiscussionPost(ctx, job.member, job.post, job.text, job.visible, job.images) })
	}
	running.Wait()
	return ctx.Err()
}

func (s *Server) deliverDiscussionPost(ctx context.Context, member store.DiscussionMember, post store.DiscussionPost, text string, visible []store.DiscussionPost, images []string) {
	err := s.sendDiscussionMaterials(ctx, member.ConversationID, post.ID, text, images)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		failure := discussionFailure(err)
		if _, err := s.settleDiscussionPost(ctx, post.ID, member.ConversationID, "", &failure); err != nil {
			log.Printf("Settle discussion launch: %v", err)
		}
		return
	}
	if err := s.db.MarkDiscussionDelivery(ctx, member.ID, visible); err != nil {
		log.Printf("Record discussion delivery: %v", err)
	}
}

func (s *Server) sendDiscussionPrompt(ctx context.Context, conversationID, postID, text string, images []string) error {
	conversation, err := s.db.Conversation(ctx, conversationID)
	if err != nil {
		return err
	}
	if conversation.SessionID == nil {
		conversation, err = s.startFreeChat(ctx, conversationID, nil)
		if err != nil {
			return err
		}
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	if conversation.SessionID == nil {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	value, found := s.chatSessions.Load(*conversation.SessionID)
	if !found {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	defer stage.mu.Unlock()
	return s.sendChatMessage(ctx, conn, stage, conversation, conversationInput{ID: conversationID, Text: text, Images: images, Queue: true, Ref: discussionRefPrefix + postID})
}

func discussionFailure(err error) string {
	var rejection *protocol.RPCError
	if errors.As(err, &rejection) && rejection.Data != nil {
		if rejection.Error() == "" || rejection.Error() == rejection.Data.Reason {
			return rejection.Data.Reason
		}
		return rejection.Data.Reason + "\n" + rejection.Error()
	}
	return err.Error()
}

func (s *Server) observeDiscussionTurns(stage *chatSession, items []chatItem, reconnectChanged bool) {
	const prefix = "turn:" + discussionRefPrefix
	for _, item := range items {
		id, _ := item["id"].(string)
		postID, groupTurn := strings.CutPrefix(id, prefix)
		if !groupTurn || item["kind"] != "turn" {
			continue
		}
		failure := chatStateText(item["error"])
		if state := item["state"]; state != "completed" && failure == nil {
			failure = new(fmt.Sprint(state))
		}
		reply := discussionTurnReply(stage.chat.page(), postID)
		s.runDiscussionWork(func() error {
			conversation, err := s.db.Conversation(s.ctx, stage.conversationID)
			if err != nil || conversation.DiscussionID == nil {
				return err
			}
			id := *conversation.DiscussionID
			return s.forDiscussion(id, func() error {
				post, err := s.settleDiscussionPost(s.ctx, postID, stage.conversationID, reply, failure)
				if err != nil || post == nil {
					return err
				}
				if _, err := s.announceDiscussion(s.ctx, id); err != nil {
					return err
				}
				return s.advanceDiscussion(s.ctx, id)
			})
		})
	}
	if !strings.HasPrefix(stage.chat.turnRef, discussionRefPrefix) {
		return
	}
	var plans []string
	changed := reconnectChanged
	for _, item := range items {
		if item["kind"] != "approval" && item["kind"] != "question" {
			continue
		}
		request, _ := item["requestId"].(string)
		if request == "" {
			continue
		}
		changed = true
		if stage.chat.pending[request].Plan {
			plans = append(plans, request)
		}
	}
	if changed {
		s.runDiscussionWork(func() error {
			return s.updateDiscussionActivity(stage.conversationID, plans)
		})
	}
}

func (s *Server) updateDiscussionActivity(conversationID string, plans []string) error {
	conversation, err := s.db.Conversation(s.ctx, conversationID)
	if err != nil || conversation.DiscussionID == nil {
		return err
	}
	if !conversation.WorkspaceReadOnly && derefText(conversation.ChatOptions.PermissionMode) != "readOnly" {
		plans = nil
	}
	for _, requestID := range plans {
		_, _ = s.conversationCallWithInput(s.ctx, nil, "conversations.respond", nil, conversationInput{
			ID: conversationID, RequestID: requestID, Decision: "deny",
			Message: "这是只读讨论，不执行计划。请不要提交计划，直接把你的看法作为文字回答写出来。",
		})
	}
	id := *conversation.DiscussionID
	return s.forDiscussion(id, func() error {
		_, err := s.announceDiscussion(s.ctx, id)
		return err
	})
}

func (s *Server) settleDiscussionPost(ctx context.Context, id, conversation, reply string, failure *string) (*store.DiscussionPost, error) {
	if failure == nil && strings.TrimSpace(reply) == "" {
		failure = new("no-reply")
	}
	post, err := s.db.SettleDiscussionPost(ctx, id, conversation, reply, failure, new(discussionReviewVerdict(reply)), discussionStance(reply))
	if post != nil && err == nil {
		s.announceDiscussionPosts(post.DiscussionID, []store.DiscussionPost{*post})
	}
	return post, err
}

func discussionTurnReply(items []chatItem, postID string) string {
	ref := discussionRefPrefix + postID
	for index, item := range items {
		if item["id"] == "u:"+ref {
			return turnReplyText(items[index+1:], ref)
		}
	}
	return ""
}

func turnReplyText(items []chatItem, ref string) string {
	var lines []string
	for _, item := range items {
		if item["kind"] == "turn" && item["id"] == "turn:"+ref || item["kind"] == "user" {
			break
		}
		if item["kind"] == "assistant" {
			if text, _ := item["text"].(string); strings.TrimSpace(text) != "" {
				lines = append(lines, strings.TrimSpace(text))
			}
		}
	}
	return strings.Join(lines, "\n\n")
}

func discussionUnseen(d store.Discussion, member store.DiscussionMember, kind string, history []store.DiscussionPost) []store.DiscussionPost {
	var visible []store.DiscussionPost
	for _, post := range history {
		if post.State != "done" || post.Kind == "notice" || derefText(post.MemberID) == member.ID || slices.Contains(post.Delivered, member.ID) ||
			kind == "opening" && post.MemberID != nil && post.Round > d.TopicStart {
			continue
		}
		if d.Format == "roundtable" && kind != "opening" && post.Kind == "user" && post.ReplyTo != nil {
			if index := slices.IndexFunc(history, func(entry store.DiscussionPost) bool { return entry.ID == *post.ReplyTo }); index >= 0 {
				post.Quoted = &history[index]
			}
		}
		visible = append(visible, post)
	}
	return visible
}

func discussionLastLine(reply string) string {
	for _, line := range slices.Backward(strings.Split(reply, "\n")) {
		if text := discussionPositionMarks.ReplaceAllString(line, ""); text != "" {
			return text
		}
	}
	return ""
}

func discussionHoldsPosition(reply string) bool {
	line := discussionLastLine(reply)
	return strings.HasPrefix(line, "立场：维持") || strings.HasPrefix(line, "立场:维持")
}

func discussionReviewVerdict(reply string) string {
	line := discussionLastLine(reply)
	if strings.HasPrefix(line, "结论：通过") || strings.HasPrefix(line, "结论:通过") {
		return "pass"
	}
	return "change"
}
