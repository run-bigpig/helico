package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"helico/internal/store"
)

func validateDiscussionMeeting(meeting *store.DiscussionMeeting, format string) error {
	if meeting == nil {
		return nil
	}
	meeting.Background = strings.TrimSpace(meeting.Background)
	if textLength(meeting.Background) > 8000 {
		return invalid("discussion background exceeds the limit")
	}
	if err := validateDiscussionMaterials(meeting.Materials); err != nil {
		return err
	}
	if meeting.Order != "" && meeting.Order != "sequential" {
		return invalid("invalid discussion speaking order")
	}
	if format != "roundtable" && (meeting.Order != "" || meeting.RoundRecap || meeting.Consensus != nil) {
		return invalid("speaking order, recap and voting are roundtable settings")
	}
	if vote := meeting.Consensus; vote != nil {
		vote.Proposal = strings.TrimSpace(vote.Proposal)
		if vote.Proposal == "" || textLength(vote.Proposal) > 2000 || vote.Threshold < 51 || vote.Threshold > 100 {
			return invalid("invalid discussion proposal or agreement threshold")
		}
	}
	return nil
}

func discussionMaterialLines(meeting *store.DiscussionMeeting) []string {
	if meeting == nil {
		return nil
	}
	var lines []string
	if meeting.Background != "" {
		lines = append(lines, "", "## 议题背景", meeting.Background)
	}
	lines = append(lines, discussionMediaLines(&meeting.DiscussionMedia, "共享资料")...)
	return lines
}

func discussionStance(text string) *string {
	line := discussionLastLine(text)
	switch line {
	case "表态：同意", "表态:同意":
		return new("agree")
	case "表态：反对", "表态:反对":
		return new("disagree")
	case "表态：保留", "表态:保留":
		return new("abstain")
	default:
		return nil
	}
}

func discussionBallot(d store.Discussion, members []store.DiscussionMember, answers map[string]store.DiscussionPost) bool {
	if d.Meeting == nil || d.Meeting.Consensus == nil || d.TopicStart != 0 || len(members) < 2 ||
		len(d.RoundRoster) > 0 && len(members) != len(d.RoundRoster) {
		return false
	}
	agree := 0
	for _, member := range members {
		answer := answers[member.ID]
		if answer.State != "done" || answer.Stance == nil {
			return false
		}
		if *answer.Stance == "agree" {
			agree++
		}
	}
	return agree*100 >= len(members)*d.Meeting.Consensus.Threshold
}

func discussionCurrentRoundMembers(d store.Discussion) []store.DiscussionMember {
	if len(d.RoundRoster) == 0 {
		return d.Members
	}
	return slices.DeleteFunc(slices.Clone(d.Members), func(member store.DiscussionMember) bool {
		return !slices.Contains(d.RoundRoster, member.ID)
	})
}

func discussionRoundtableAnswers(d store.Discussion, posts []store.DiscussionPost) map[string]store.DiscussionPost {
	answers := make(map[string]store.DiscussionPost)
	serial := d.Meeting != nil && d.Meeting.Order == "sequential" && d.Round > d.TopicStart+1
	for _, post := range posts {
		if post.Round == d.Round && post.MemberID != nil && (post.Kind == "opening" || post.Kind == "rebuttal") && post.Stage == nil {
			if serial && len(d.RoundRoster) != 0 && *post.MemberID == d.RoundRoster[0] {
				// A repeated first speaker starts a retry of an entirely failed round.
				clear(answers)
			}
			answers[*post.MemberID] = post
		}
	}
	return answers
}

func (s *Server) advanceRoundtable(ctx context.Context, d store.Discussion, posts []store.DiscussionPost) (bool, error) {
	answers := discussionRoundtableAnswers(d, posts)
	members := discussionCurrentRoundMembers(d)
	if d.Meeting != nil && d.Meeting.Order == "sequential" && d.Round > d.TopicStart+1 {
		for index, member := range members {
			if answers[member.ID].ID == "" {
				return true, s.launchDiscussionPosts(ctx, d, "round", d.Round, members[index:index+1], posts)
			}
		}
	}
	answered, holds := 0, true
	for _, member := range members {
		if answer := answers[member.ID]; answer.State == "done" {
			answered++
			holds = holds && discussionHoldsPosition(answer.Text)
		}
	}
	if answered == 0 {
		return false, s.setDiscussionState(ctx, d, "paused", "这一轮没有成员成功发言，讨论已暂停；继续时会重试这一轮。")
	}
	if d.Meeting != nil && d.Meeting.RoundRecap &&
		!slices.ContainsFunc(posts, func(post store.DiscussionPost) bool { return post.Kind == "recap" && post.Round == d.Round }) {
		return true, s.launchDiscussionPosts(ctx, d, "recap", d.Round, discussionChair(d), posts)
	}
	reason := derefText(d.EndReason)
	if reason == "" {
		switch {
		case discussionBallot(d, members, answers):
			reason = "consensus"
		case d.Round >= d.LastRound:
			reason = "round-limit"
		case (d.Meeting == nil || d.Meeting.Consensus == nil || d.TopicStart != 0) && d.Round >= d.TopicStart+2 && answered == len(members) && holds:
			reason = "positions-held"
		}
	}
	if reason != "" {
		d.EndReason = &reason
		return true, s.launchDiscussionPosts(ctx, d, "summary", d.Round, discussionChair(d), posts)
	}
	return true, s.launchDiscussionPosts(ctx, d, "round", d.Round+1, d.Members, posts)
}

func discussionRecapPrompt(d store.Discussion, member store.DiscussionMember, round int, history []store.DiscussionPost) string {
	var entries []store.DiscussionPost
	for _, entry := range history {
		if entry.Round == round && entry.State == "done" && (entry.Kind == "opening" || entry.Kind == "rebuttal") {
			entries = append(entries, entry)
		}
	}
	lines := []string{fmt.Sprintf("## 第 %d 轮小结", round-d.TopicStart), "你是主持人。根据本轮发言简短归纳达成的一致、仍有分歧的问题和下一轮需要核实的事项。讨论仍可继续。", ""}
	lines = append(lines, discussionPostLines(d, entries)...)
	lines = append(lines, discussionRules(d, member)...)
	return strings.Join(lines, "\n")
}

func discussionRoundNeedsRetry(d store.Discussion, posts []store.DiscussionPost) bool {
	members := discussionCurrentRoundMembers(d)
	answers := discussionRoundtableAnswers(d, posts)
	if d.Meeting != nil && d.Meeting.Order == "sequential" && d.Round > d.TopicStart+1 &&
		slices.ContainsFunc(members, func(member store.DiscussionMember) bool { return answers[member.ID].ID == "" }) {
		return false
	}
	return !slices.ContainsFunc(members, func(member store.DiscussionMember) bool { return answers[member.ID].State == "done" })
}

func discussionTopic(d store.Discussion, history []store.DiscussionPost) (string, string) {
	for _, entry := range slices.Backward(history) {
		if entry.Topic {
			return entry.Text, entry.ID
		}
	}
	return d.Topic, ""
}

func discussionVoteInstruction(d store.Discussion) string {
	if d.Meeting == nil || d.Meeting.Consensus == nil || d.TopicStart != 0 {
		return ""
	}
	return "\n\n## 本轮表态\n用户的提案：" + d.Meeting.Consensus.Proposal +
		"\n在正文里解释理由。最后另起一行，只写「表态：同意」「表态：反对」「表态：保留」三者之一。"
}

func discussionReplyPrompt(d store.Discussion, member store.DiscussionMember, question store.DiscussionPost, paths []string, visible, history []store.DiscussionPost) string {
	lines := []string{"## 用户点名问你"}
	if len(paths) != 0 {
		lines = append(lines, "相关项目："+strings.Join(paths, "、"), "")
	}
	topic, _ := discussionTopic(d, history)
	lines = append(lines, "当前议题："+topic, describeDiscussionMember(d, member))
	if !discussionHasResponded(member, history) {
		lines = append(lines, discussionMaterialLines(d.Meeting)...)
	}
	lines = append(lines, "", question.Text)
	lines = append(lines, discussionMediaLines(question.Media, "发言资料")...)
	if question.ReplyTo != nil {
		if index := slices.IndexFunc(history, func(entry store.DiscussionPost) bool { return entry.ID == *question.ReplyTo }); index >= 0 {
			lines = append(lines, "", "用户引用的原发言：")
			lines = append(lines, discussionPostLines(d, history[index:index+1])...)
			visible = slices.DeleteFunc(slices.Clone(visible), func(entry store.DiscussionPost) bool { return entry.ID == *question.ReplyTo })
		}
	}
	if len(visible) != 0 {
		lines = append(lines, "", "此前尚未提供给你的公开发言：", "")
		lines = append(lines, discussionPostLines(d, visible)...)
	}
	lines = append(lines, "", "请直接回答用户。", "")
	lines = append(lines, discussionRules(d, member)...)
	return strings.Join(lines, "\n")
}
