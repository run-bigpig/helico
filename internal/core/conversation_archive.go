package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) setConversationArchived(ctx context.Context, id string, archived bool) (store.Conversation, error) {
	s.agentDelegation.mu.Lock()
	defer s.agentDelegation.mu.Unlock()
	s.worktreeWrites.Lock()
	defer s.worktreeWrites.Unlock()
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return conversation, err
	}
	switch {
	case conversation.TaskID != nil:
		return conversation, protocol.Reject("task-conversation", "this conversation runs a task; go on from the task")
	case conversation.SquadRunID != nil || conversation.ParentConversationID != nil:
		return conversation, protocol.Reject("squad-managed", "squad-managed")
	case conversation.DiscussionID != nil:
		return conversation, protocol.Reject("discussion-member", "a group chat member is put away with its group chat")
	case (conversation.ArchivedAt != nil) == archived:
		return s.conversationView(conversation), nil
	}
	children, helpers, err := s.db.ArchiveMembers(ctx, id, archived)
	if err != nil {
		return conversation, err
	}
	members := append([]string{id}, children...)
	var removed []string
	if archived {
		members = append(slices.Clone(children), id)
		for _, helper := range helpers {
			tree, err := s.db.ConversationTree(ctx, helper)
			if err != nil {
				return conversation, err
			}
			removed = append(removed, tree...)
		}
	}
	guarded := append(slices.Clone(members), removed...)
	slices.Sort(guarded)
	release, err := s.lockConversationLaunches(slices.Compact(guarded))
	if err != nil {
		return conversation, err
	}
	defer release()
	var failed, restored []store.CleanedWorktree
	if archived {
		if err := s.stopConversationSession(ctx, id, stopIdleChat); err != nil {
			return conversation, err
		}
		if err := s.cancelAgentCallsForParent(ctx, id); err != nil {
			return conversation, err
		}
		for _, member := range append(slices.Clone(children), removed...) {
			if err := s.stopConversationSession(ctx, member, stopAnyChat); err != nil {
				return conversation, err
			}
		}
	} else {
		worktrees, err := s.db.CleanedWorktrees(ctx, id)
		if err != nil {
			return conversation, err
		}
		var paths []string
		_ = json.Unmarshal(conversation.ProjectPaths, &paths)
		for _, worktree := range worktrees {
			key := worktreePathKey(worktree.Dir)
			if !slices.ContainsFunc(paths, func(path string) bool { return worktreePathContains(key, worktreePathKey(path)) }) {
				failed = append(failed, worktree)
				continue
			}
			if fileops.IsDirectory(worktree.Dir) {
				continue
			}
			if err := s.restoreManagedCheckout(ctx, worktree); err != nil {
				failed = append(failed, worktree)
			} else {
				restored = append(restored, worktree)
			}
		}
	}
	if err := s.db.SetConversationArchived(ctx, id, members, removed, archived, failed); err != nil {
		return conversation, err
	}
	for _, helper := range removed {
		s.conversationDeleted(helper)
	}
	if len(removed) != 0 {
		s.cleanRemovedConversations(removed, nil, nil)
	}
	for _, member := range members {
		s.broadcastConversation(ctx, member)
	}
	if len(restored) != 0 {
		s.broadcast("worktrees.changed", struct{}{})
		s.setupRestoredWorktrees(id, restored)
	}
	conversation, err = s.db.Conversation(ctx, id)
	return s.conversationView(conversation), err
}

func (s *Server) restoreManagedCheckout(ctx context.Context, worktree store.CleanedWorktree) error {
	root, rootErr := resolveWorktreePath(filepath.Join(s.dataHome, "worktrees"))
	dir, dirErr := resolveWorktreePath(worktree.Dir)
	if rootErr != nil || dirErr != nil || !worktreePathContains(root, dir) || fileops.SameDirectory(root, dir) || !filepath.IsAbs(worktree.Repo) {
		return protocol.Reject("worktree-failed", "invalid worktree recovery path")
	}
	if worktree.Branch != nil && git.HasCommit(ctx, worktree.Repo, "refs/heads/"+*worktree.Branch) {
		if err := addWorktree(ctx, worktree.Repo, dir, "--quiet", "--", dir, *worktree.Branch); err == nil {
			return nil
		}
	}
	if head := git.Commit(ctx, worktree.Repo, worktree.Head); head != "" {
		return addWorktree(ctx, worktree.Repo, dir, "--quiet", "--detach", "--", dir, head)
	}
	return protocol.Reject("worktree-failed", "the old worktree commit is unavailable")
}

func resolveWorktreePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", protocol.Reject("worktree-failed", "worktree path must be absolute")
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil || !os.IsNotExist(err) {
		return resolved, err
	}
	if filepath.Dir(path) == path {
		return "", os.ErrNotExist
	}
	// Resolve the parent of a removed checkout, including a linked data directory.
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return "", protocol.Reject("worktree-failed", "worktree path no longer resolves")
	}
	parent, err := resolveWorktreePath(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}

func worktreePathContains(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Server) setupRestoredWorktrees(id string, restored []store.CleanedWorktree) {
	var work []projectCommandWork
	for _, checkout := range restored {
		info, err := s.projectConfig(checkout.Repo)
		if err == nil && info != nil && info.Trusted {
			work = append(work, projectCommandWork{checkout.Repo, checkout.Dir, info.Config})
			s.worktreeSetups.Store(worktreePathKey(checkout.Dir), struct{}{})
		}
	}
	if len(work) == 0 {
		return
	}
	go func() {
		defer func() {
			for _, project := range work {
				s.worktreeSetups.Delete(worktreePathKey(project.checkout))
			}
		}()
		if conn, err := s.sessionDaemon(s.ctx); err == nil {
			s.runProjectWork(s.ctx, conn, id, "setup", work)
		}
	}()
}
