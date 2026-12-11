package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) addDiscussionMember(ctx context.Context, d store.Discussion, member store.DiscussionMember) error {
	if d.Format != "roundtable" {
		return protocol.Reject("discussion-member-format", "discussion-member-format")
	}
	if len(d.Members) >= 5 {
		return protocol.Reject("discussion-member-full", "discussion-member-full")
	}
	var projects []string
	if err := json.Unmarshal(d.ProjectPaths, &projects); err != nil {
		return err
	}
	launch, err := s.prepareDiscussionMember(ctx, d.Title, &member, projects)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(d.Members, func(existing store.DiscussionMember) bool { return strings.EqualFold(existing.Name, member.Name) }) {
		return protocol.Reject("discussion-member-name-taken", "a member is already called "+member.Name)
	}
	if launch.Managed {
		if err := os.MkdirAll(launch.CWD, 0700); err != nil {
			return err
		}
	}
	post, err := s.db.AddDiscussionMember(ctx, d, member, launch, discussionNotice(d, member.Name+" 加入了讨论，下一轮开始发言。"))
	if err != nil {
		removeEmptyDiscussionWorkspaces([]store.ChatLaunch{launch})
		return err
	}
	s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
	return nil
}

func (s *Server) removeDiscussionMember(ctx context.Context, d store.Discussion, memberID string) error {
	if len(memberID) != 36 || uuid.Validate(memberID) != nil {
		return invalid("invalid discussion member")
	}
	index := slices.IndexFunc(d.Members, func(member store.DiscussionMember) bool { return member.ID == memberID })
	if index < 0 {
		return protocol.Reject("discussion-member-not-found", "no member "+memberID)
	}
	member := d.Members[index]
	switch {
	case d.Format != "roundtable":
		return protocol.Reject("discussion-member-format", "discussion-member-format")
	case len(d.Members) <= 2:
		return protocol.Reject("discussion-member-too-few", "discussion-member-too-few")
	case d.ChairID == memberID:
		return protocol.Reject("discussion-member-chair", "discussion-member-chair")
	case member.Status != "idle":
		return protocol.Reject("discussion-member-busy", "discussion-member-busy")
	}
	ids, err := s.db.ConversationTree(ctx, member.ConversationID)
	if err != nil {
		return err
	}
	release, err := s.prepareConversationRemoval(ctx, ids)
	if err != nil {
		return err
	}
	defer release()
	post, err := s.db.RemoveDiscussionMember(ctx, d, member, ids, discussionNotice(d, member.Name+" 离开了讨论。"))
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.conversationDeleted(id)
	}
	s.cleanRemovedConversations(ids, nil, nil)
	s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
	return nil
}

func (s *Server) setDiscussionProjects(ctx context.Context, d store.Discussion, requested []string) error {
	if len(requested) == 0 || len(requested) > 10 {
		return invalid("expected one to ten project paths")
	}
	if discussionBusy(d) {
		return protocol.Reject("discussion-member-busy", "discussion-member-busy")
	}
	var previous []string
	if err := json.Unmarshal(d.ProjectPaths, &previous); err != nil {
		return err
	}
	if len(previous) == 0 {
		return protocol.Reject("discussion-no-projects", "discussion-no-projects")
	}
	primary := previous[0]
	if strings.TrimSpace(requested[0]) != primary {
		return protocol.Reject("primary-fixed", "the first project stays")
	}
	extras, picked, err := s.resolveConversationProjects(requested[1:], []string{primary})
	if err != nil {
		return err
	}
	projects := append([]string{primary}, extras...)
	if slices.Equal(previous, projects) {
		return nil
	}
	ids := make([]string, 0, len(d.Members))
	for _, member := range d.Members {
		ids = append(ids, member.ConversationID)
	}
	release, err := s.lockConversationLaunches(ids)
	if err != nil {
		return err
	}
	defer release()
	var restart []string
	for _, id := range ids {
		conversation, err := s.db.Conversation(ctx, id)
		if err != nil {
			return err
		}
		if conversation.SessionID != nil {
			if err := s.stopConversationSession(ctx, id, stopIdleChat); err != nil {
				return err
			}
			restart = append(restart, id)
		}
	}
	starts := make(map[string]string)
	for _, project := range extras {
		if head := git.Commit(ctx, project, "HEAD"); head != "" {
			starts[project] = head
		}
	}
	names := make([]string, 0, len(projects))
	for _, project := range projects {
		names = append(names, filepath.Base(project))
	}
	post, err := s.db.SetDiscussionProjects(ctx, d, projects, picked, starts, discussionNotice(d, "项目改为："+strings.Join(names, "、")))
	if err != nil {
		return err
	}
	s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
	for _, id := range ids {
		s.broadcastConversation(ctx, id)
	}
	for _, id := range restart {
		if _, err := s.launchFreeChat(ctx, id, nil); err != nil {
			return err
		}
	}
	return nil
}

// Some native modes (notably Claude's ask) also backed the locked workspace of older groups.
func discussionModeRestrictsTools(conversation store.Conversation) bool {
	return conversation.DiscussionID != nil && agentCallCallerReadOnly(conversation)
}

func discussionNotice(d store.Discussion, text string) store.DiscussionPost {
	return store.DiscussionPost{ID: uuid.NewString(), DiscussionID: d.ID, Round: d.Round, Kind: "notice", Text: text, State: "done", Mentions: json.RawMessage("[]")}
}
