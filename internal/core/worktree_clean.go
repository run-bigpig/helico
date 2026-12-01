package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
	"helico/internal/store"
)

type worktreeCleanResult struct {
	Path    string  `json:"path"`
	Removed bool    `json:"removed"`
	Reason  *string `json:"reason"`
}

func (s *Server) cleanWorktreesCall(raw json.RawMessage) ([]worktreeCleanResult, error) {
	var input struct{ Paths []string }
	if json.Unmarshal(raw, &input) != nil || len(input.Paths) == 0 || len(input.Paths) > 500 || slices.Contains(input.Paths, "") {
		return nil, invalid("paths must contain 1–500 nonempty strings")
	}
	ctx := s.ctx
	s.worktreeWrites.Lock()
	defer s.worktreeWrites.Unlock()
	worktrees, err := s.inspectManagedWorktrees(ctx, worktreeInspection{})
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]managedWorktree, len(worktrees))
	for _, tree := range worktrees {
		byPath[worktreePathKey(tree.Path)] = tree
	}
	results := make([]worktreeCleanResult, 0, len(input.Paths))
	for _, requested := range input.Paths {
		key := worktreePathKey(requested)
		worktree, ok := byPath[key]
		if !ok {
			results = append(results, worktreeCleanResult{Path: requested, Reason: optionalText("worktree-not-found")})
			continue
		}
		result := worktreeCleanResult{Path: worktree.Path}
		if err := s.cleanManagedWorktree(ctx, worktree, key, false); err != nil {
			reason := "worktree-failed"
			var rejected *protocol.RPCError
			if errors.As(err, &rejected) && rejected.Data != nil && rejected.Data.Reason != "" {
				reason = rejected.Data.Reason
			}
			if reason == "worktree-failed" {
				log.Printf("clean worktree %q: %v", worktree.Path, err)
			}
			result.Reason = &reason
		} else {
			result.Removed = true
			delete(byPath, key)
		}
		results = append(results, result)
	}
	s.broadcast("worktrees.changed", struct{}{})
	return results, nil
}

func (s *Server) cleanManagedWorktree(ctx context.Context, worktree managedWorktree, key string, automatic bool) error {
	var task protocol.Task
	var err error
	if worktree.TaskID != nil {
		s.taskWrites.Lock()
		task, err = s.db.Task(ctx, *worktree.TaskID)
		if err == nil {
			switch {
			case task.Status != protocol.Done && task.Status != protocol.Abandoned:
				err = protocol.Reject("task-active", "task-active")
			case s.taskOperations[task.ID] != "" || task.SquadID != nil:
				err = protocol.Reject("worktree-in-use", "worktree-in-use")
			default:
				s.taskOperations[task.ID] = "run-in-progress"
			}
		}
		s.taskWrites.Unlock()
		if err != nil {
			return err
		}
		defer func() {
			s.taskWrites.Lock()
			delete(s.taskOperations, task.ID)
			s.taskWrites.Unlock()
		}()
	}
	if reason := worktreeCleanBlocker(worktree); reason != "" {
		return protocol.Reject(reason, reason)
	}
	var archiveOwners []string
	activeUsers, err := s.db.WorktreeConversations(ctx)
	if err != nil {
		return err
	}
	for _, conversation := range activeUsers {
		if conversation.TaskID != nil && *conversation.TaskID == task.ID ||
			worktree.AgentCall != nil && conversation.AgentCallID != nil && *conversation.AgentCallID == worktree.AgentCall.ID {
			continue
		}
		var paths []string
		_ = json.Unmarshal(conversation.ProjectPaths, &paths)
		if !slices.ContainsFunc(paths, func(path string) bool { return worktreePathContains(key, worktreePathKey(path)) }) {
			continue
		}
		if conversation.ArchivedAt == nil || conversation.SessionID != nil {
			return protocol.Reject("conversation-open", "conversation-open")
		}
		archiveOwners = append(archiveOwners, conversation.ID)
	}
	if task.ConversationID != nil {
		if err := s.stopConversationSession(ctx, *task.ConversationID, stopChatBetweenTurns); err != nil {
			return err
		}
	}
	if worktree.AgentCall != nil && worktree.ConversationID != nil {
		if _, err := s.db.Conversation(ctx, *worktree.ConversationID); err == nil {
			if err := s.stopConversationSession(ctx, *worktree.ConversationID, stopChatBetweenTurns); err != nil {
				return err
			}
		} else if !isConversationMissing(err) {
			return err
		}
	}
	return s.removeManagedWorktree(ctx, worktree, key, task, archiveOwners, automatic)
}

func isConversationMissing(err error) bool {
	var rejected *protocol.RPCError
	return errors.As(err, &rejected) && rejected.Data != nil && rejected.Data.Reason == "conversation-not-found"
}

func worktreeCleanBlocker(worktree managedWorktree) string {
	switch {
	case worktree.AgentCall != nil && worktree.AgentCall.Open:
		return "delegation-open"
	case worktree.ConversationID != nil && worktree.AgentCall == nil && !worktree.ConversationArchived:
		return "conversation-open"
	case worktree.InUse:
		return "worktree-in-use"
	case worktree.Locked:
		return "worktree-locked"
	case worktree.Changes == nil:
		return "worktree-unreadable"
	case *worktree.Changes > 0:
		return "worktree-dirty"
	case worktree.Alone:
		return "worktree-alone"
	default:
		return ""
	}
}

func (s *Server) removeManagedWorktree(ctx context.Context, worktree managedWorktree, key string, task protocol.Task, archiveOwners []string, automatic bool) error {
	dir, err := resolveWorktreePath(worktree.Path)
	root, rootErr := resolveWorktreePath(filepath.Join(s.dataHome, "worktrees"))
	if err != nil || rootErr != nil || !worktreePathContains(root, dir) || fileops.SameDirectory(root, dir) ||
		worktree.Repo == nil || fileops.SameDirectory(*worktree.Repo, dir) || !linkedCheckout(ctx, *worktree.Repo, dir) {
		return protocol.Reject("worktree-failed", "the managed checkout no longer matches its Git repository")
	}
	releaseGit, err := s.lockGitDirectories(ctx, []string{*worktree.Repo}, false)
	if err != nil {
		return err
	}
	defer releaseGit()
	// Recheck detached commits and lock status after stopping the Agent, before removing the checkout.
	current := inspectManagedWorktree(ctx, managedCheckout{path: dir})
	if reason := worktreeCleanBlocker(current); reason != "" {
		return protocol.Reject(reason, reason)
	}
	if automatic && !worktreeCanBeRemade(ctx, dir, *worktree.Repo) {
		return protocol.Reject("worktree-dirty", "the worktree contains ignored files that are not recreated")
	}
	if len(archiveOwners) > 0 {
		head := git.Commit(ctx, dir, "HEAD")
		if head == "" {
			return protocol.Reject("worktree-unreadable", "worktree-unreadable")
		}
		if err := s.db.RememberCleanedWorktree(ctx, archiveOwners, store.CleanedWorktree{Dir: dir, Repo: *worktree.Repo, Branch: current.Branch, Head: head}); err != nil {
			return err
		}
	}
	if err := worktreeGit(ctx, *worktree.Repo, "worktree", "remove", "--", dir); err != nil {
		return err
	}
	if task.ID != "" && slices.ContainsFunc(task.Repos, func(repo protocol.TaskRepo) bool {
		return repo.WorktreePath != nil && worktreePathKey(*repo.WorktreePath) == key
	}) {
		saved, err := s.db.SaveTask(ctx, task.ID, false, func(task *protocol.Task, _ func(string) (protocol.Task, error)) error {
			for i, repo := range task.Repos {
				if repo.WorktreePath != nil && worktreePathKey(*repo.WorktreePath) == key {
					task.Repos[i].WorktreePath = nil
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		s.taskChanged(saved)
	}
	if worktree.AgentCall != nil {
		if err := s.db.MarkCallWorktreeRemoved(ctx, worktree.AgentCall.ID); err != nil {
			return err
		}
	}
	s.worktreeSizes.mu.Lock()
	delete(s.worktreeSizes.entries, worktree.Path)
	s.worktreeSizes.mu.Unlock()
	for parent := filepath.Dir(dir); worktreePathContains(root, parent) && !fileops.SameDirectory(root, parent); parent = filepath.Dir(parent) {
		if info, err := os.Lstat(parent); err != nil || !info.IsDir() {
			break
		}
		if err := os.Remove(parent); err != nil {
			break
		}
	}
	return nil
}
