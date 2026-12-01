package core

import (
	"context"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"helico/internal/git"
)

func (s *Server) maintainWorktrees() {
	defer close(s.worktreeMaintenanceDone)
	first := time.NewTimer(time.Minute)
	hourly := time.NewTicker(time.Hour)
	defer first.Stop()
	defer hourly.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-first.C:
		case <-hourly.C:
		case <-s.worktreeMaintenanceWake:
		}
		if err := s.sweepWorktreeMaintenance(s.ctx, time.Now()); err != nil && s.ctx.Err() == nil {
			log.Printf("maintain worktrees: %v", err)
		}
	}
}

func (s *Server) sweepWorktreeMaintenance(ctx context.Context, now time.Time) error {
	settings, _, err := loadChatSettings(filepath.Join(s.dataHome, "chat-settings.json"))
	if err != nil {
		return err
	}
	if days := settings.AutoArchiveDays; days != nil {
		before := now.Add(-time.Duration(*days) * 24 * time.Hour).UnixMilli()
		ids, err := s.db.IdleConversations(ctx, before)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			_, _ = s.setConversationArchived(ctx, id, true) // Busy and recently removed conversations are retried at the next sweep.
		}
	}
	if days := settings.WorktreeCleanDays; days != nil {
		return s.cleanInactiveWorktrees(ctx, now.Add(-time.Duration(*days)*24*time.Hour).UnixMilli())
	}
	return nil
}

func (s *Server) cleanInactiveWorktrees(ctx context.Context, before int64) error {
	worktrees, err := s.inspectManagedWorktrees(ctx, worktreeInspection{idleOnly: true})
	if err != nil {
		return err
	}
	removed := false
	for _, worktree := range worktrees {
		if worktreeCleanBlocker(worktree) != "" {
			continue
		}
		since := worktree.TouchedAt
		s.worktreeWrites.Lock()
		if worktree.ConversationID != nil {
			conversation, err := s.db.Conversation(ctx, *worktree.ConversationID)
			if err != nil || conversation.ArchivedAt == nil {
				s.worktreeWrites.Unlock()
				continue
			}
			since = *conversation.ArchivedAt
		}
		if since <= before {
			if err := s.cleanManagedWorktree(ctx, worktree, worktreePathKey(worktree.Path), true); err == nil {
				removed = true
			}
		}
		s.worktreeWrites.Unlock()
	}
	if removed {
		s.broadcast("worktrees.changed", struct{}{})
	}
	return ctx.Err()
}

var remadeWorktreeFolders = []string{
	"node_modules", ".pnpm-store", "bower_components", "vendor", "dist", "build", "out", "target", "bin", "obj",
	".next", ".nuxt", ".svelte-kit", ".turbo", ".parcel-cache", ".vite", ".cache", ".eslintcache", "coverage", ".nyc_output",
	"__pycache__", ".venv", "venv", ".tox", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".gradle", ".DS_Store",
}

func worktreeCanBeRemade(ctx context.Context, dir, repo string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	git := git.Command(ctx, "--no-optional-locks", "-C", dir, "status", "--porcelain=v1", "-z", "--ignored=matching")
	output, err := git.Output()
	if err != nil {
		return false
	}
	var copied []string
	if project, err := readProjectConfig(repo); err == nil && project != nil {
		copied = project.Config.Copy
	}
	for entry := range strings.SplitSeq(string(output), "\x00") {
		path, ignored := strings.CutPrefix(entry, "!! ")
		if ignored && !worktreeArtifactIsRemade(strings.TrimSuffix(path, "/"), copied) {
			return false
		}
	}
	return true
}

func worktreeArtifactIsRemade(path string, copied []string) bool {
	for _, entry := range copied {
		entry = strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(entry), "./"), "/")
		if path == entry || strings.HasPrefix(path, entry+"/") {
			return true
		}
	}
	for segment := range strings.SplitSeq(path, "/") {
		if slices.Contains(remadeWorktreeFolders, segment) {
			return true
		}
	}
	return strings.HasSuffix(path, ".log") || strings.HasSuffix(path, ".pyc") || strings.HasSuffix(path, ".tsbuildinfo")
}
