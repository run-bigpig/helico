package core

import (
	"context"
	"log"
	"time"

	"helico/internal/daemon"
)

const idleChatDelay = 30 * time.Minute

func (s *Server) maintainIdleChats() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case t := <-ticker.C:
			s.releaseIdleChats(s.ctx, t.Add(-idleChatDelay).UnixMilli())
		}
	}
}

func (s *Server) releaseIdleChats(ctx context.Context, before int64) int {
	stages, err := s.db.ActiveStages(ctx)
	if err != nil || len(stages) == 0 {
		return 0
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Restore conversations before releasing idle agents: %v", err)
		}
		return 0
	}
	released := 0
	s.chatSessions.Range(func(_, value any) bool {
		if ctx.Err() != nil {
			return false
		}
		if s.releaseIdleChat(ctx, conn, value.(*chatSession), before) {
			released++
		}
		return true
	})
	return released
}

func (s *Server) releaseIdleChat(ctx context.Context, conn *daemon.Client, stage *chatSession, before int64) bool {
	stage.mu.Lock()
	_, launching := s.chatLaunching.Load(stage.conversationID)
	idle := stage.source == conn && !stage.starting && !stage.handoffStarting && !stage.stopping && !stage.exited &&
		!launching && stage.chat.ready() && stage.activity() == "idle" && len(stage.chat.queue) == 0 &&
		(before == 0 || stage.chat.lastActive < before)
	if idle {
		stage.stopping = true
	}
	stage.mu.Unlock()
	if !idle {
		return false
	}
	if _, err := s.waitForChatStop(ctx, conn, stage); err != nil {
		if ctx.Err() == nil {
			log.Printf("Release idle agent %s: %v", stage.conversationID, err)
		}
		return false
	}
	return true
}
