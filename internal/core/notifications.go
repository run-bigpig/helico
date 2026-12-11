package core

import (
	"helico/internal/protocol"
	"helico/internal/store"
)

func (s *Server) broadcast(method string, params any) {
	notification := protocol.Notification{JSONRPC: "2.0", Method: method, Params: params}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		if c.channelToolID.Load() != nil || c.pullRequestToolID.Load() != nil || c.pluginToolID.Load() != nil || c.terminalToolID.Load() != nil || c.dshTools.Load() != nil || c.piTools.Load() != nil ||
			c.gateway && (c.mobileID.Load() == nil || !mobileNotification(method)) {
			continue
		}
		if change, ok := params.(agentUsageChanged); ok && !readableAgentUsage(c.readableUsageKinds(), change.Usage) {
			continue
		}
		c.send(notification)
	}
}

func (s *Server) taskChanged(task protocol.Task) {
	s.wakeSchedules()
	s.queuePullRequestDiscovery(task)
	s.broadcast("tasks.changed", protocol.TaskChanged{Task: task})
	if mobile := s.mobile.Load(); mobile != nil {
		mobile.observeMobileTask(task)
	}
}

func (s *Server) taskDeleted(id string) {
	s.wakeSchedules()
	s.broadcast("tasks.deleted", protocol.TaskDeleted{ID: id})
	if mobile := s.mobile.Load(); mobile != nil {
		mobile.mu.Lock()
		delete(mobile.tasks, id)
		mobile.mu.Unlock()
	}
}

func (s *Server) conversationChanged(conversation store.Conversation) {
	s.wakeSchedules()
	s.broadcast("conversations.changed", mobileConversationChanged{Conversation: conversation})
}

type mobileConversationChanged struct {
	Conversation store.Conversation `json:"conversation"`
}

func (s *Server) conversationDeleted(id string) {
	s.wakeSchedules()
	s.broadcast("conversations.deleted", map[string]string{"id": id})
}
