package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) discussionWriteCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var input struct {
		ID, Title, Action, Text string
		Pinned, Archived        *bool
		Mentions                []string
		MemberID                string
		ReplyTo                 *string
		Media                   *store.DiscussionMedia
		Member                  *store.DiscussionMember
		ProjectPaths            []string
	}
	if json.Unmarshal(raw, &input) != nil || len(input.ID) != 36 || uuid.Validate(input.ID) != nil {
		return nil, invalid("invalid discussion parameters")
	}
	var result any
	err := s.forDiscussion(input.ID, func() error {
		discussions, err := s.db.Discussions(ctx, input.ID)
		if err != nil {
			return err
		}
		d := discussions[0]
		switch method {
		case "discussions.rename":
			title := strings.TrimSpace(input.Title)
			if title == "" || textLength(title) > 200 {
				return invalid("invalid discussion title")
			}
			err = s.db.SetDiscussionTitle(ctx, d.ID, title)
		case "discussions.setPinned":
			if input.Pinned == nil {
				return invalid("pinned must be a boolean")
			}
			if (*input.Pinned) != (d.PinnedAt != nil) {
				err = s.db.SetDiscussionPinned(ctx, d.ID, *input.Pinned)
			}
		case "discussions.setArchived":
			if input.Archived == nil {
				return invalid("archived must be a boolean")
			}
			err = s.setDiscussionArchived(ctx, d, *input.Archived)
		case "discussions.delete":
			result = terminalOK
			return s.deleteDiscussion(ctx, d)
		default:
			if d.ArchivedAt != nil {
				return protocol.Reject("discussion-archived", "take the group chat out of the archive first")
			}
			switch method {
			case "discussions.addMember":
				if input.Member == nil {
					return invalid("expected a discussion member")
				}
				err = s.addDiscussionMember(ctx, d, *input.Member)
			case "discussions.removeMember":
				err = s.removeDiscussionMember(ctx, d, input.MemberID)
			case "discussions.setProjects":
				err = s.setDiscussionProjects(ctx, d, input.ProjectPaths)
			case "discussions.control":
				err = s.controlDiscussion(ctx, d, input.Action)
			case "discussions.post", "discussions.newTopic":
				result, err = s.writeDiscussionMessage(ctx, d, method, input.Text, input.Mentions, input.ReplyTo, input.Media)
				return err
			}
		}
		if err != nil {
			return err
		}
		result, err = s.announceDiscussion(ctx, d.ID)
		return err
	})
	return result, err
}

func discussionBusy(d store.Discussion) bool {
	return d.State == "running" || d.State == "pausing" || slices.ContainsFunc(d.Members, func(member store.DiscussionMember) bool {
		return member.Status != "idle"
	})
}

func (s *Server) setDiscussionArchived(ctx context.Context, d store.Discussion, archive bool) error {
	if (d.ArchivedAt != nil) == archive {
		return nil
	}
	if archive {
		if discussionBusy(d) {
			return protocol.Reject("discussion-busy", "the turns out now go first")
		}
		for _, member := range d.Members {
			if err := s.stopConversationSession(ctx, member.ConversationID, stopAnyChat); err != nil {
				return err
			}
		}
	}
	return s.db.SetDiscussionArchived(ctx, d.ID, archive)
}

func (s *Server) deleteDiscussion(ctx context.Context, d store.Discussion) error {
	if err := s.db.UpdateDiscussionProgress(ctx, d.ID, "paused", d.Step, d.Round, d.LastRound); err != nil {
		return err
	}
	for _, member := range d.Members {
		conversation, err := s.db.Conversation(ctx, member.ConversationID)
		if err != nil {
			var rejected *protocol.RPCError
			if value, ok := err.(*protocol.RPCError); ok {
				rejected = value
			}
			if rejected != nil && rejected.Data != nil && rejected.Data.Reason == "conversation-not-found" {
				continue
			}
			return err
		}
		if err := s.deleteFreeConversation(ctx, conversation); err != nil {
			return err
		}
	}
	if err := s.db.DeleteDiscussion(ctx, d.ID); err != nil {
		return err
	}
	s.broadcast("discussions.deleted", map[string]string{"id": d.ID})
	return nil
}

func (s *Server) controlDiscussion(ctx context.Context, d store.Discussion, action string) error {
	summing := derefText(d.Step) == "summary" && (d.State == "running" || d.State == "pausing")
	running := d.State == "running" || d.State == "pausing"
	switch action {
	case "pause", "stop":
		if summing && action == "pause" {
			return protocol.Reject("discussion-summing-up", "discussion-summing-up")
		}
		if !running || action == "pause" && d.State == "pausing" {
			return protocol.Reject("discussion-not-running", "discussion-not-running")
		}
		if err := s.db.UpdateDiscussionProgress(ctx, d.ID, "pausing", d.Step, d.Round, d.LastRound); err != nil {
			return err
		}
		if action == "stop" {
			for _, member := range d.Members {
				if member.Status == "working" || member.Status == "awaiting" {
					_, _ = s.conversationCallWithInput(ctx, nil, "conversations.interrupt", nil, conversationInput{ID: member.ConversationID})
				}
			}
		}
		s.wakeDiscussion(d.ID)
		return nil
	case "resume":
		if d.State != "paused" && d.State != "pausing" {
			return protocol.Reject("discussion-not-paused", "discussion-not-paused")
		}
	case "nextRound":
		if d.Format == "research" {
			return protocol.Reject("discussion-format", "discussion-format")
		}
		if d.State != "paused" && d.State != "done" {
			return protocol.Reject("discussion-not-paused", "discussion-not-paused")
		}
	case "conclude":
		if d.State == "done" {
			return protocol.Reject("discussion-done", "discussion-done")
		}
		if summing {
			return protocol.Reject("discussion-summing-up", "discussion-summing-up")
		}
	default:
		return invalid("invalid discussion action")
	}
	if d.Format != "roundtable" {
		return s.controlDiscussionFormat(ctx, d, action)
	}
	posts, err := s.db.DiscussionPosts(ctx, d.ID)
	if err != nil {
		return err
	}
	if action == "nextRound" {
		d.State, d.LastRound, d.EndReason = "running", d.Round+1, nil
		if err := s.launchDiscussionPosts(ctx, d, "round", d.Round+1, d.Members, posts); err != nil {
			return err
		}
		s.wakeDiscussion(d.ID)
		return nil
	}
	if action == "conclude" {
		if err := s.db.RequestDiscussionConclusion(ctx, d.ID, d.Round); err != nil {
			return err
		}
		d.LastRound, d.EndReason = d.Round, new("manual")
	} else if err := s.db.UpdateDiscussionProgress(ctx, d.ID, "running", d.Step, d.Round, d.LastRound); err != nil {
		return err
	}
	d.State = "running"
	pending := slices.ContainsFunc(posts, func(post store.DiscussionPost) bool { return post.State == "pending" })
	if !pending {
		step := derefText(d.Step)
		switch {
		case action == "conclude" || action == "resume" && step == "summary":
			summaryDone := slices.ContainsFunc(posts, func(post store.DiscussionPost) bool {
				return post.Round == d.Round && post.Kind == "summary" && post.State == "done"
			})
			if action == "conclude" || !summaryDone {
				if err := s.launchDiscussionPosts(ctx, d, "summary", d.Round, discussionChair(d), posts); err != nil {
					return err
				}
			}
		case action == "resume" && d.Round > 0 && discussionRoundNeedsRetry(d, posts):
			members := discussionCurrentRoundMembers(d)
			if d.Meeting != nil && d.Meeting.Order == "sequential" && d.Round > d.TopicStart+1 && len(members) > 1 {
				// Retry the round with its saved seat order from the first speaker.
				d.RoundRoster = nil
			}
			if err := s.launchDiscussionPosts(ctx, d, "round", d.Round, members, posts); err != nil {
				return err
			}
		}
	}
	s.wakeDiscussion(d.ID)
	return nil
}

func discussionChair(d store.Discussion) []store.DiscussionMember {
	for index, member := range d.Members {
		if member.ID == d.ChairID {
			return d.Members[index : index+1]
		}
	}
	return d.Members[:min(1, len(d.Members))]
}

func (s *Server) writeDiscussionMessage(ctx context.Context, d store.Discussion, method, text string, mentions []string, replyTo *string, media *store.DiscussionMedia) (store.DiscussionPost, error) {
	text = strings.TrimSpace(text)
	hasMedia := media != nil && (len(media.Materials) != 0 || len(media.Images) != 0)
	if text == "" && (!hasMedia || method == "discussions.newTopic") || textLength(text) > 20_000 || len(mentions) > 5 {
		return store.DiscussionPost{}, invalid("invalid discussion message")
	}
	if err := s.resolveDiscussionMedia(media); err != nil {
		return store.DiscussionPost{}, err
	}
	post := store.DiscussionPost{ID: uuid.NewString(), DiscussionID: d.ID, Round: d.Round, Kind: "user", Text: text, State: "done", Media: media,
		Mentions: json.RawMessage("[]")}
	if method == "discussions.newTopic" {
		if d.Format != "roundtable" {
			return store.DiscussionPost{}, protocol.Reject("discussion-format", "a review or research keeps its topic")
		}
		if discussionBusy(d) {
			return store.DiscussionPost{}, protocol.Reject("discussion-busy", "the turns out now go first")
		}
		history, err := s.db.DiscussionPosts(ctx, d.ID)
		if err != nil {
			return store.DiscussionPost{}, err
		}
		topic, _ := discussionTopic(d, history)
		if d.Title == discussionTitle(topic) {
			d.Title = discussionTitle(text)
		}
		post.Round, post.Topic = d.Round+1, true
		post, err = s.db.NewDiscussionTopic(ctx, d, post)
		if err != nil {
			return store.DiscussionPost{}, err
		}
		s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
		_, err = s.announceDiscussion(ctx, d.ID)
		if err == nil {
			s.wakeDiscussion(d.ID)
		}
		return post, err
	}
	named := []string{}
	var members []store.DiscussionMember
	for _, id := range mentions {
		if uuid.Validate(id) != nil || len(id) != 36 {
			return store.DiscussionPost{}, invalid("invalid discussion mention")
		}
		if slices.Contains(named, id) {
			continue
		}
		index := slices.IndexFunc(d.Members, func(member store.DiscussionMember) bool { return member.ID == id })
		if index < 0 {
			return store.DiscussionPost{}, protocol.Reject("discussion-member-not-found", "no member "+id)
		}
		member := d.Members[index]
		if member.Status != "idle" {
			return store.DiscussionPost{}, protocol.Reject("discussion-member-busy", "a member named is still answering")
		}
		members, named = append(members, member), append(named, id)
	}
	if len(named) != 0 && d.Format != "roundtable" && discussionBusy(d) {
		return store.DiscussionPost{}, protocol.Reject("discussion-busy", "members are named once the review is not running")
	}
	post.Mentions = encodeJSON(named)
	if replyTo != nil {
		posts, err := s.db.DiscussionPosts(ctx, d.ID)
		if err != nil {
			return store.DiscussionPost{}, err
		}
		if !slices.ContainsFunc(posts, func(entry store.DiscussionPost) bool {
			return entry.ID == *replyTo && entry.State == "done" && entry.Kind != "notice"
		}) {
			return store.DiscussionPost{}, invalid("invalid quoted discussion post")
		}
		post.ReplyTo = replyTo
	}
	if len(members) != 0 {
		if err := s.postDiscussionReplies(ctx, d, &post, members); err != nil {
			return store.DiscussionPost{}, err
		}
		return post, nil
	}
	post, err := s.db.AddDiscussionPost(ctx, post)
	if err != nil {
		return store.DiscussionPost{}, err
	}
	s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
	if d.State == "paused" || d.State == "done" {
		switch d.Format {
		case "roundtable":
			if err := s.db.UpdateDiscussionProgress(ctx, d.ID, "running", nil, d.Round, d.Round+1); err != nil {
				return store.DiscussionPost{}, err
			}
			s.wakeDiscussion(d.ID)
		case "review":
			s.runDiscussionWork(func() error {
				return s.forDiscussion(d.ID, func() error {
					discussions, err := s.db.Discussions(s.ctx, d.ID)
					if err != nil {
						return err
					}
					current := discussions[0]
					if current.ArchivedAt != nil || current.State != "paused" && current.State != "done" {
						return nil
					}
					return s.controlDiscussionFormat(s.ctx, current, "nextRound")
				})
			})
		}
	}
	_, err = s.announceDiscussion(ctx, d.ID)
	return post, err
}

func (s *Server) postDiscussionReplies(ctx context.Context, d store.Discussion, post *store.DiscussionPost, members []store.DiscussionMember) error {
	history, err := s.db.DiscussionPosts(ctx, d.ID)
	if err != nil {
		return err
	}
	added := []store.DiscussionPost{*post}
	for _, member := range members {
		added = append(added, store.DiscussionPost{ID: uuid.NewString(), DiscussionID: d.ID, Round: d.Round,
			Kind: "reply", State: "pending", ReplyTo: new(post.ID), MemberID: new(member.ID), Mentions: json.RawMessage("[]")})
	}
	if err := s.db.AddDiscussionReplies(ctx, added); err != nil {
		return err
	}
	*post = added[0]
	s.announceDiscussionPosts(d.ID, added)
	if _, err := s.announceDiscussion(ctx, d.ID); err != nil {
		return err
	}
	s.runDiscussionWork(func() error {
		return s.forDiscussion(d.ID, func() error {
			var paths []string
			_ = json.Unmarshal(d.ProjectPaths, &paths)
			for index, member := range members {
				visible := discussionUnseen(d, member, "reply", history)
				text := discussionReplyPrompt(d, member, *post, paths, visible, history)
				question := *post
				if question.ReplyTo != nil {
					if index := slices.IndexFunc(history, func(entry store.DiscussionPost) bool { return entry.ID == *question.ReplyTo }); index >= 0 {
						question.Quoted = &history[index]
					}
				}
				delivered := append(visible, question)
				images := discussionImages(d, !discussionHasResponded(member, history), delivered)
				s.deliverDiscussionPost(s.ctx, member, added[index+1], text, delivered, images)
			}
			return s.advanceDiscussion(s.ctx, d.ID)
		})
	})
	return nil
}
