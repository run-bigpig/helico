package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"helico/internal/store"
)

func (s *Server) advanceDiscussionFormat(ctx context.Context, d store.Discussion, posts []store.DiscussionPost, retry bool) (bool, error) {
	if d.Format == "research" {
		return s.advanceResearch(ctx, d, posts, retry)
	}
	return s.advanceReview(ctx, d, posts, retry)
}

func discussionOtherMembers(d store.Discussion) []store.DiscussionMember {
	var others []store.DiscussionMember
	for _, member := range d.Members {
		if member.ID != d.ChairID {
			others = append(others, member)
		}
	}
	return others
}

func discussionRoundAnswers(posts []store.DiscussionPost, round int) map[string]store.DiscussionPost {
	answers := make(map[string]store.DiscussionPost)
	for _, post := range posts {
		if post.Round == round && post.MemberID != nil && post.Stage != nil && derefText(post.Stage) != "final" {
			answers[*post.MemberID] = post
		}
	}
	return answers
}

func reviewRound(round int) (stage string, version int) {
	switch {
	case round == 1:
		return "draft", 1
	case round%2 == 0:
		return "review", round / 2
	default:
		return "revise", (round + 1) / 2
	}
}

func (s *Server) advanceReview(ctx context.Context, d store.Discussion, posts []store.DiscussionPost, retry bool) (bool, error) {
	chair, reviewers := discussionChair(d), discussionOtherMembers(d)
	if d.Round == 0 {
		return true, s.dispatchDiscussionFormat(ctx, d, 1, chair, posts)
	}
	if derefText(d.Step) == "summary" {
		return false, s.finishReview(ctx, d, posts, reviewers)
	}
	stage, version := reviewRound(d.Round)
	answers := discussionRoundAnswers(posts, d.Round)
	if stage != "review" {
		if answers[d.ChairID].State != "done" {
			if retry {
				return true, s.dispatchDiscussionFormat(ctx, d, d.Round, chair, posts)
			}
			return false, s.setDiscussionState(ctx, d, "paused", fmt.Sprintf("作者没能写出第 %d 版，评审已暂停；继续时重试。", version))
		}
		if d.Round >= d.LastRound {
			return false, s.finishReview(ctx, d, posts, reviewers)
		}
		return true, s.dispatchDiscussionFormat(ctx, d, d.Round+1, reviewers, posts)
	}
	missing, names := missingDiscussionAnswers(reviewers, answers)
	if len(missing) != 0 {
		if retry {
			return true, s.dispatchDiscussionFormat(ctx, d, d.Round, missing, posts)
		}
		notice := fmt.Sprintf("第 %d 版没有评审完成，评审已暂停；继续时重试。", version)
		if len(missing) != len(reviewers) {
			who := "这一位"
			if len(missing) > 1 {
				who = "他们"
			}
			notice = fmt.Sprintf("%s 没有完成第 %d 版的评审，评审已暂停；继续时只重试%s。", strings.Join(names, "、"), version, who)
		}
		return false, s.setDiscussionState(ctx, d, "paused", notice)
	}
	var passed = len(reviewers) != 0 && !slices.ContainsFunc(reviewers, func(member store.DiscussionMember) bool {
		return derefText(answers[member.ID].Verdict) != "pass"
	})
	if passed || d.Round >= d.LastRound {
		return false, s.finishReview(ctx, d, posts, reviewers)
	}
	return true, s.dispatchDiscussionFormat(ctx, d, d.Round+1, chair, posts)
}

func (s *Server) finishReview(ctx context.Context, d store.Discussion, posts []store.DiscussionPost, reviewers []store.DiscussionMember) error {
	for _, draft := range slices.Backward(posts) {
		stage := derefText(draft.Stage)
		if (stage != "draft" && stage != "revise") || draft.State != "done" || derefText(draft.MemberID) != d.ChairID {
			continue
		}
		_, version := reviewRound(draft.Round)
		if draft.Version != nil {
			version = *draft.Version
		}
		answers := discussionRoundAnswers(posts, draft.Round+1)
		verdict := "pass"
		if len(reviewers) == 0 || slices.ContainsFunc(reviewers, func(member store.DiscussionMember) bool {
			review := answers[member.ID]
			return review.State != "done" || derefText(review.Verdict) != "pass"
		}) {
			verdict = "change"
		}
		reason := "revision-limit"
		if derefText(d.Step) == "summary" {
			reason = "manual"
		} else if verdict == "pass" {
			reason = "review-passed"
		}
		post, err := s.db.FinishDiscussionDraft(ctx, store.DiscussionPost{ID: uuid.NewString(), DiscussionID: d.ID, Round: d.Round,
			Kind: "summary", MemberID: &d.ChairID, Text: draft.Text, State: "done", Stage: new("final"), Version: &version, Verdict: &verdict,
			Mentions: json.RawMessage("[]")}, reason)
		if err != nil {
			return err
		}
		s.announceDiscussionPosts(d.ID, []store.DiscussionPost{post})
		_, err = s.announceDiscussion(ctx, d.ID)
		return err
	}
	return s.setDiscussionState(ctx, d, "paused", "还没有写好的稿件，评审已暂停；继续时重试起草。")
}

func (s *Server) advanceResearch(ctx context.Context, d store.Discussion, posts []store.DiscussionPost, retry bool) (bool, error) {
	chair, researchers := discussionChair(d), discussionOtherMembers(d)
	answers := discussionRoundAnswers(posts, d.Round)
	switch d.Round {
	case 0:
		return true, s.dispatchDiscussionFormat(ctx, d, 1, chair, posts)
	case 1:
		split := answers[d.ChairID]
		if split.State != "done" {
			if retry {
				return true, s.dispatchDiscussionFormat(ctx, d, 1, chair, posts)
			}
			return false, s.setDiscussionState(ctx, d, "paused", "主持人没能拆好题，调研已暂停；继续时重试。")
		}
		parts := researchAssignments(d, split.Text)
		var names []string
		for _, member := range researchers {
			if parts[member.ID] == "" {
				names = append(names, member.Name)
			}
		}
		if len(names) != 0 {
			if retry {
				return true, s.dispatchDiscussionFormat(ctx, d, 1, chair, posts)
			}
			return false, s.setDiscussionState(ctx, d, "paused", "拆题没有给 "+strings.Join(names, "、")+" 分配要查的事，调研已暂停；继续时请主持人重新拆题。")
		}
		return true, s.dispatchDiscussionFormat(ctx, d, 2, researchers, posts)
	case 2:
		missing, names := missingDiscussionAnswers(researchers, answers)
		if len(missing) > 0 && !(derefText(d.Step) == "summary" && len(missing) < len(researchers)) {
			if retry {
				return true, s.dispatchDiscussionFormat(ctx, d, 2, missing, posts)
			}
			return false, s.setDiscussionState(ctx, d, "paused", strings.Join(names, "、")+" 没有查完，调研已暂停；继续时只重试没查完的。")
		}
		return true, s.dispatchDiscussionFormat(ctx, d, 3, chair, posts)
	default:
		report := slices.ContainsFunc(posts, func(post store.DiscussionPost) bool {
			return post.Round == d.Round && derefText(post.Stage) == "final" && derefText(post.MemberID) == d.ChairID && post.State == "done"
		})
		if report {
			reason := "report-complete"
			if derefText(d.Step) == "summary" {
				reason = "manual"
			}
			if err := s.db.FinishDiscussionReport(ctx, d.ID, reason); err != nil {
				return false, err
			}
			_, err := s.announceDiscussion(ctx, d.ID)
			return false, err
		}
		if retry {
			return true, s.dispatchDiscussionFormat(ctx, d, d.Round, chair, posts)
		}
		return false, s.setDiscussionState(ctx, d, "paused", "主持人没能写出报告，调研已暂停；继续时重试。")
	}
}

func missingDiscussionAnswers(members []store.DiscussionMember, answers map[string]store.DiscussionPost) ([]store.DiscussionMember, []string) {
	var missing []store.DiscussionMember
	var names []string
	for _, member := range members {
		if answers[member.ID].State != "done" {
			missing, names = append(missing, member), append(names, member.Name)
		}
	}
	return missing, names
}

var researchHeading = regexp.MustCompile(`^\s*#*\s*\**\s*分工\s*[:：]?\s*\**\s*$`)
var researchPart = regexp.MustCompile(`^\s*[-*]?\s*(?:\*\*)?([^:：*]+?)(?:\*\*)?\s*[:：]\s*(.+)$`)

func researchAssignments(d store.Discussion, text string) map[string]string {
	parts := make(map[string]string)
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, researchHeading.MatchString)
	if start < 0 {
		return parts
	}
	for _, line := range lines[start+1:] {
		if len(parts) > 0 && strings.HasPrefix(strings.TrimSpace(line), "#") {
			break
		}
		match := researchPart.FindStringSubmatch(line)
		if len(match) != 3 {
			continue
		}
		for _, member := range d.Members {
			name := strings.TrimSpace(match[1])
			if member.ID != d.ChairID && parts[member.ID] == "" && (strings.EqualFold(name, member.Name) ||
				d.Anonymous && strings.EqualFold(name, discussionSpeaker(d, member.ID))) {
				parts[member.ID] = strings.TrimSpace(match[2])
			}
		}
	}
	return parts
}

func (s *Server) dispatchDiscussionFormat(ctx context.Context, d store.Discussion, round int, members []store.DiscussionMember, history []store.DiscussionPost) error {
	step, kind := "round", "rebuttal"
	var stage string
	var version *int
	var assignments map[string]string
	if d.Format == "review" {
		value, number := reviewRound(round)
		stage, version = value, &number
		if stage == "draft" {
			kind = "opening"
		}
	} else {
		switch round {
		case 1:
			stage, kind = "split", "opening"
		case 2:
			stage, kind = "research", "opening"
			for _, post := range slices.Backward(history) {
				if derefText(post.Stage) == "split" && post.State == "done" {
					assignments = researchAssignments(d, post.Text)
					break
				}
			}
		default:
			stage, kind = "final", "summary"
		}
		if derefText(d.Step) == "summary" {
			step = "summary"
		}
	}
	batch := make([]discussionDispatch, 0, len(members))
	for _, member := range members {
		post := newDiscussionTurn(d.ID, member.ID, kind, round)
		post.Stage, post.Version = &stage, version
		visible := discussionUnseen(d, member, kind, history)
		switch stage {
		case "review":
			visible = slices.DeleteFunc(visible, func(entry store.DiscussionPost) bool {
				return derefText(entry.MemberID) != d.ChairID && entry.Kind != "user"
			})
		case "split", "research", "draft":
			visible = slices.DeleteFunc(visible, func(entry store.DiscussionPost) bool { return entry.Kind != "user" })
		}
		first := !discussionHasResponded(member, history)
		text := discussionFormatTurnPrompt(d, member, post, visible, assignments[member.ID], first)
		batch = append(batch, discussionDispatch{member: member, post: post, text: text, visible: visible, images: discussionImages(d, first, visible)})
	}
	return s.dispatchDiscussionPosts(ctx, d, step, round, batch)
}

func (s *Server) controlDiscussionFormat(ctx context.Context, d store.Discussion, action string) error {
	posts, err := s.db.DiscussionPosts(ctx, d.ID)
	if err != nil {
		return err
	}
	pending := slices.ContainsFunc(posts, func(post store.DiscussionPost) bool { return post.State == "pending" })
	step, last := d.Step, d.LastRound
	next := d.Round
	if action == "conclude" {
		step = new("summary")
	} else if action == "nextRound" {
		next = max(1, d.Round) + 1
		finish := next
		if next%2 != 0 {
			finish++
		}
		step, last = new("round"), max(last, finish)
	}
	if err := s.db.UpdateDiscussionProgress(ctx, d.ID, "running", step, d.Round, last); err != nil {
		return err
	}
	retry := action == "resume" && d.State == "paused"
	d.State, d.Step, d.LastRound = "running", step, last
	if !pending {
		if action == "nextRound" {
			members := discussionChair(d)
			if next%2 == 0 {
				members = discussionOtherMembers(d)
			}
			if err := s.dispatchDiscussionFormat(ctx, d, next, members, posts); err != nil {
				return err
			}
		} else if _, err := s.advanceDiscussionFormat(ctx, d, posts, retry); err != nil {
			return err
		}
	}
	s.wakeDiscussion(d.ID)
	return nil
}
