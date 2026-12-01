package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"helico/internal/browser"
	"helico/internal/protocol"
)

type chatAsk struct {
	Kind      string                 `json:"kind"`
	Host      string                 `json:"host,omitempty"`
	URL       string                 `json:"url,omitempty"`
	Title     string                 `json:"title,omitempty"`
	Detail    string                 `json:"detail,omitempty"`
	Command   string                 `json:"command,omitempty"`
	Cwd       string                 `json:"cwd,omitempty"`
	Questions []protocol.DSHQuestion `json:"questions,omitempty"`
	RunModes  []string               `json:"runModes,omitempty"`
	Digest    string                 `json:"digest,omitempty"`
}

type browserAllowance struct{ conversation, host string }

type browserApproval struct {
	link     *browser.HostLink
	check    browser.HostCheck
	deadline time.Time
}

func browserApprovalItem(id string, ask chatAsk) chatItem {
	choice := func(id, decision, scope string) map[string]any {
		grants := []map[string]any{}
		if scope != "" {
			grants = append(grants, map[string]any{"kind": "host", "values": []string{ask.Host}, "scope": scope, "behavior": "allow"})
		}
		return map[string]any{"id": id, "decision": decision, "grants": grants}
	}
	return chatItem{"kind": "approval", "requestId": id, "tool": "browser_host", "title": ask.Host, "detail": ask.URL,
		"toolItemId": nil, "resolution": nil, "decisions": []string{"allow", "allowForSession", "deny"}, "choices": []map[string]any{
			choice("allow", "allow", ""), choice("allowForSession", "allowForSession", "run"),
			choice("allowAlways", "allowForSession", "user"), choice("deny", "deny", ""),
		}}
}

func resolveBrowserCheck(ctx context.Context, link *browser.HostLink, id string, allow bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = link.Call(ctx, "host.resolve", map[string]any{"checkId": id, "allow": allow}, nil)
}

func (s *Server) askBrowserHost(link *browser.HostLink, check browser.HostCheck, sessionID string) error {
	if _, err := s.readyDaemon(s.ctx); err != nil {
		return err
	}
	value, found := s.chatSessions.Load(sessionID)
	if !found {
		return protocol.Reject("chat-not-running", "the conversation is not running")
	}
	stage := value.(*chatSession)
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if stage.exited || stage.stopping {
		return protocol.Reject("chat-not-running", "the conversation is not running")
	}
	id := uuid.NewString()
	records := []chatRecord{{Dir: "ask", At: time.Now().UnixMilli(), RequestID: id, Ask: &chatAsk{Kind: "browser-host", Host: check.Host, URL: check.URL}}}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	s.browser.mu.Lock()
	if s.browser.requests == nil {
		s.browser.requests = make(map[string]browserApproval)
	}
	s.browser.requests[id] = browserApproval{link, check, time.Now().Add(25 * time.Second)}
	s.browser.mu.Unlock()
	if err := s.applyChatRecords(s.ctx, stage, records); err != nil {
		s.cancelBrowserHost(id)
		return err
	}
	go s.broadcastConversation(s.ctx, stage.conversationID)
	return nil
}

func (s *Server) cancelBrowserHost(id string) {
	s.browser.mu.Lock()
	request, found := s.browser.requests[id]
	delete(s.browser.requests, id)
	s.browser.mu.Unlock()
	if found {
		go resolveBrowserCheck(s.ctx, request.link, request.check.CheckID, false)
	}
}

// The conversation's chat stage is locked by its regular response handler.
func (s *Server) answerBrowserHost(ctx context.Context, stage *chatSession, input conversationInput) error {
	s.browser.mu.Lock()
	request, found := s.browser.requests[input.RequestID]
	s.browser.mu.Unlock()
	if !found {
		return protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
	}
	choice := input.Choice
	if choice == "" {
		choice = input.Decision
	}
	resolution, once := "", false
	switch choice {
	case "allow":
		if input.Decision == "allow" {
			resolution, once = "allowed", true
		}
	case "allowForSession", "allowAlways":
		if input.Decision == "allowForSession" {
			resolution = "allowedForSession"
		}
	case "deny":
		if input.Decision == "deny" {
			resolution = "denied"
		}
	}
	if resolution == "" {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	if choice == "allowAlways" {
		if err := s.db.AllowBrowserSite(ctx, request.check.Host); err != nil {
			return err
		}
	}
	records := []chatRecord{{Dir: "answer", At: time.Now().UnixMilli(), RequestID: input.RequestID, Resolution: resolution, Chosen: choice}}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	s.browser.mu.Lock()
	delete(s.browser.requests, input.RequestID)
	if choice == "allowForSession" || once && time.Now().After(request.deadline) {
		if s.browser.allowed == nil {
			s.browser.allowed = make(map[browserAllowance]bool)
		}
		s.browser.allowed[browserAllowance{stage.conversationID, request.check.Host}] = once
	}
	s.browser.mu.Unlock()
	go resolveBrowserCheck(s.ctx, request.link, request.check.CheckID, resolution != "denied")
	return s.applyChatRecords(ctx, stage, records)
}

func (s *Server) browserSiteCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "browser.sites" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.db.BrowserSites(ctx)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	host := issues.text(fields["host"], []any{"host"}, 1, 253, false)
	if err := issues.err(); err != nil {
		return nil, err
	}
	// The renderer sends back the exact key returned by browser.sites.
	// Keep legacy keys, including bracketed IP addresses, removable.
	return terminalOK, s.db.ForgetBrowserSite(ctx, *host)
}
