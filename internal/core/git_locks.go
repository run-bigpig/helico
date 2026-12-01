package core

import (
	"context"

	"helico/internal/git"
	"helico/internal/protocol"
)

func (s *Server) broadcastGitChanged() {
	s.gitStatusRevision.Add(1)
	s.broadcast("git.changed", struct{}{})
}

func (s *Server) lockGitWrites(keys, checkouts []string) (func(), error) {
	s.gitWritesMu.Lock()
	for _, key := range keys {
		if s.gitWrites[key] {
			s.gitWritesMu.Unlock()
			return nil, protocol.Reject("git-busy", "这个仓库已有 Git 操作进行中。")
		}
	}
	for _, checkout := range checkouts {
		if s.gitAgentCheckouts[checkout] > 0 {
			s.gitWritesMu.Unlock()
			return nil, protocol.Reject("chat-busy", "chat-busy")
		}
	}
	if s.gitWrites == nil {
		s.gitWrites = make(map[string]bool)
	}
	for _, key := range keys {
		s.gitWrites[key] = true
	}
	s.gitWritesMu.Unlock()
	if len(keys) > 0 {
		s.broadcastGitChanged()
	}
	return func() {
		s.gitWritesMu.Lock()
		for _, key := range keys {
			delete(s.gitWrites, key)
		}
		s.gitWritesMu.Unlock()
		if len(keys) > 0 {
			s.broadcastGitChanged()
		}
	}, nil
}

func (s *Server) lockGitDirectories(ctx context.Context, dirs []string, requireIdle bool) (func(), error) {
	keys, checkouts := []string{}, []string{}
	seen := make(map[string]bool)
	for _, dir := range dirs {
		if key := git.RepositoryKey(ctx, dir); key != "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
		if requireIdle {
			if checkout := git.CheckoutDirectory(ctx, dir); checkout != "" {
				checkouts = append(checkouts, worktreePathKey(checkout))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := s.lockGitWrites(keys, checkouts)
	if err != nil {
		return nil, err
	}
	for _, checkout := range checkouts {
		_, _, busy, err := s.gitWorktreeBindings(ctx, map[string]bool{checkout: true}, checkout, "")
		if err != nil || busy {
			release()
			if err == nil {
				err = protocol.Reject("chat-busy", "chat-busy")
			}
			return nil, err
		}
	}
	return release, nil
}

func (s *Server) gitWriteInProgress(key string) bool {
	s.gitWritesMu.Lock()
	defer s.gitWritesMu.Unlock()
	return s.gitWrites[key]
}

func (s *Server) gitAgentStarting(dir string) bool {
	s.gitWritesMu.Lock()
	defer s.gitWritesMu.Unlock()
	return s.gitAgentCheckouts[worktreePathKey(dir)] > 0
}

// Reserves the agent's checkouts until its launch or turn is visible in chat state.
func (s *Server) admitGitAgent(ctx context.Context, dirs ...string) (func(), error) {
	repositories := make(map[string]bool)
	checkouts := make(map[string]bool)
	for _, dir := range dirs {
		checkout := git.CheckoutDirectory(ctx, dir)
		if checkout == "" || checkouts[worktreePathKey(checkout)] {
			continue
		}
		checkouts[worktreePathKey(checkout)] = true
		if key := git.RepositoryKey(ctx, checkout); key != "" {
			repositories[key] = true
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.gitWritesMu.Lock()
	for key := range repositories {
		if s.gitWrites[key] {
			s.gitWritesMu.Unlock()
			return nil, protocol.Reject("git-busy", "Git 操作进行中，请完成后再发送消息。")
		}
	}
	if s.gitAgentCheckouts == nil {
		s.gitAgentCheckouts = make(map[string]int)
	}
	for checkout := range checkouts {
		s.gitAgentCheckouts[checkout]++
	}
	s.gitWritesMu.Unlock()
	return func() {
		s.gitWritesMu.Lock()
		defer s.gitWritesMu.Unlock()
		for checkout := range checkouts {
			if s.gitAgentCheckouts[checkout] <= 1 {
				delete(s.gitAgentCheckouts, checkout)
			} else {
				s.gitAgentCheckouts[checkout]--
			}
		}
	}, nil
}
