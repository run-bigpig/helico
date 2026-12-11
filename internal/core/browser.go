package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/browser"
	"helico/internal/protocol"
)

var browserClosed = browser.Status{State: "app-closed"}

const browserClosedMessage = "浏览器在 袖蝶 Helico 应用里运行，请打开 袖蝶 Helico 应用后再试"

type browserState struct {
	mu            sync.Mutex
	link          *browser.HostLink
	endpoint      browser.HostEndpoint
	tabs          []browser.TabInfo
	driving       map[string]*time.Timer
	requests      map[string]browserApproval
	allowed       map[browserAllowance]bool
	acting        map[string]bool
	userBusy      map[string]bool
	lastActed     map[string]time.Time
	historyOwners map[string]string
}

type browserTab struct {
	browser.TabInfo
	UserDriving bool `json:"userDriving"`
	AgentActing bool `json:"agentActing"`
}

type browserNavigation struct {
	browser.Navigation
	Tab browserTab `json:"tab"`
}

func (s *Server) monitorBrowserHost() {
	monitor := time.NewTicker(2 * time.Second)
	defer monitor.Stop()
	var previous *browser.HostLink
	for {
		link := s.browserLink()
		if link != previous {
			previous = link
			status := browserClosed
			if link != nil {
				_ = link.Call(s.ctx, "status", struct{}{}, &status)
			}
			s.broadcast("browser.changed", map[string]any{"status": status})
			if tabs, err := s.browserTabs(s.ctx, link); err == nil {
				s.publishBrowserTabs(tabs)
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-monitor.C:
		}
	}
}

func (s *Server) browserLink() *browser.HostLink {
	endpoint, err := browser.ReadHostEndpoint(browser.HostFile(s.dataHome))
	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	if link := s.browser.link; link != nil {
		if err == nil && endpoint == s.browser.endpoint {
			select {
			case <-link.Done():
			default:
				return link
			}
		}
		link.Close()
		s.browser.link = nil
	}
	if err != nil || s.ctx.Err() != nil {
		return nil
	}
	link, err := browser.ConnectHost(s.ctx, endpoint, func(data json.RawMessage) { s.browserEvent(endpoint, data) })
	if err != nil {
		return nil
	}
	s.browser.link, s.browser.endpoint = link, endpoint
	return link
}

func (s *Server) browserEvent(endpoint browser.HostEndpoint, raw json.RawMessage) {
	s.browser.mu.Lock()
	link := s.browser.link
	current := s.browser.endpoint == endpoint
	s.browser.mu.Unlock()
	if !current || link == nil {
		return
	}
	var event struct {
		browser.HostCheck
		Status    browser.Status
		Tabs      []browser.TabInfo
		Downloads []browser.Download
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	switch event.Event {
	case "status":
		s.broadcast("browser.changed", map[string]any{"status": event.Status})
	case "tabs":
		s.publishBrowserTabs(event.Tabs)
	case "downloads":
		s.clientsMu.Lock()
		defer s.clientsMu.Unlock()
		for client := range s.clients {
			if _, watchesAll := client.browserViews.Load(""); watchesAll {
				client.send(protocol.Notification{JSONRPC: "2.0", Method: "browser.downloadsChanged",
					Params: map[string]any{"downloads": event.Downloads}})
			}
		}
	case "userInput":
		s.markBrowserDriving(event.TabID)
	case "hostCheck":
		go s.browserHostCheck(link, event.HostCheck)
	}
}

func (s *Server) browserHostCheck(link *browser.HostLink, check browser.HostCheck) {
	allow := check.ConversationID == nil || s.browserDriving(check.TabID)
	if !allow {
		s.browser.mu.Lock()
		for _, tab := range s.browser.tabs {
			if tab.ID == check.TabID && tab.Debugging {
				allow = true
				break
			}
			if tab.ID == check.TabID && tab.UserOwned && tab.ConversationID != nil && *tab.ConversationID == *check.ConversationID {
				address, err := url.Parse(tab.URL)
				allow = err == nil && address.Hostname() == check.Host
				break
			}
		}
		s.browser.mu.Unlock()
	}
	if !allow && check.ConversationID != nil {
		if remembered, err := s.db.BrowserSiteAllowed(s.ctx, check.Host); err == nil {
			allow = remembered
		}
		if !allow {
			key := browserAllowance{*check.ConversationID, check.Host}
			s.browser.mu.Lock()
			once, remembered := s.browser.allowed[key]
			if once {
				delete(s.browser.allowed, key)
			}
			s.browser.mu.Unlock()
			allow = remembered
		}
		if !allow {
			conversation, err := s.db.Conversation(s.ctx, *check.ConversationID)
			if err == nil && conversation.ArchivedAt == nil && conversation.SessionID != nil &&
				s.askBrowserHost(link, check, *conversation.SessionID) == nil {
				return
			}
		}
	}
	resolveBrowserCheck(s.ctx, link, check.CheckID, allow)
}

func (s *Server) browserDriving(tab string) bool {
	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	return s.browser.driving[tab] != nil
}

func (s *Server) markBrowserDriving(id string) {
	s.browser.mu.Lock()
	if s.browser.driving == nil {
		s.browser.driving = make(map[string]*time.Timer)
	}
	previous := s.browser.driving[id]
	if previous != nil {
		previous.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(5*time.Second, func() {
		s.browser.mu.Lock()
		expired := s.browser.driving[id] == timer
		if expired {
			delete(s.browser.driving, id)
		}
		s.browser.mu.Unlock()
		if expired {
			s.broadcastBrowserTab(id)
		}
	})
	s.browser.driving[id] = timer
	s.browser.mu.Unlock()
	if previous == nil {
		s.broadcastBrowserTab(id)
	}
}

func (s *Server) stopBrowserDriving(id string) {
	s.browser.mu.Lock()
	timer := s.browser.driving[id]
	if timer != nil {
		timer.Stop()
		delete(s.browser.driving, id)
	}
	s.browser.mu.Unlock()
	if timer != nil {
		s.broadcastBrowserTab(id)
	}
}

func (s *Server) closeBrowserForConversation(ctx context.Context, id string) {
	s.browser.mu.Lock()
	for key := range s.browser.allowed {
		if key.conversation == id {
			delete(s.browser.allowed, key)
		}
	}
	s.browser.mu.Unlock()
	if link := s.browserLink(); link != nil {
		// The desktop may have already disconnected by the time the conversation is removed.
		_ = link.Call(ctx, "tabs.closeAll", map[string]string{"conversationId": id}, nil)
	}
}

func (s *Server) publishBrowserTabs(tabs []browser.TabInfo) {
	s.browser.mu.Lock()
	prior := s.browser.tabs
	s.browser.tabs = tabs
	s.browser.mu.Unlock()
	s.recordBrowserHistory(prior, tabs)

	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	groups := make(map[string][]browserTab)
	for _, tab := range prior {
		groups[derefText(tab.ConversationID)] = nil
	}
	for _, tab := range s.browser.tabs {
		id := derefText(tab.ConversationID)
		groups[id] = append(groups[id], s.browserTabView(tab))
	}
	for owner, visible := range groups {
		s.notifyBrowserTabs(owner, visible)
	}
}

func (s *Server) broadcastBrowserTab(id string) {
	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	for _, tab := range s.browser.tabs {
		if tab.ID == id {
			owner := derefText(tab.ConversationID)
			visible := []browserTab{}
			for _, peer := range s.browser.tabs {
				if derefText(peer.ConversationID) == owner {
					visible = append(visible, s.browserTabView(peer))
				}
			}
			s.notifyBrowserTabs(owner, visible)
			return
		}
	}
}

// Only the client viewing this conversation should follow its agent into the browser.
func (s *Server) notifyBrowserActivity(conversationID, tabID string) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		if _, watching := c.watching.Load(conversationID); watching {
			c.send(protocol.Notification{JSONRPC: "2.0", Method: "browser.agentActivity", Params: map[string]string{"conversationId": conversationID, "tabId": tabID}})
		}
	}
}

func (s *Server) notifyBrowserTabs(owner string, visible []browserTab) {
	if visible == nil {
		visible = []browserTab{}
	}
	params := map[string]any{"conversationId": optionalText(owner), "tabs": visible}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		_, all := c.browserViews.Load("")
		_, scoped := c.browserViews.Load(owner)
		if all || scoped {
			c.send(protocol.Notification{JSONRPC: "2.0", Method: "browser.tabsChanged", Params: params})
		}
	}
}

// Caller holds browser.mu while reading the manual-control timers.
func (s *Server) browserTabViews(tabs []browser.TabInfo, owner *string) []browserTab {
	result := make([]browserTab, 0, len(tabs))
	for _, tab := range tabs {
		if owner == nil || tab.ConversationID != nil && *tab.ConversationID == *owner {
			result = append(result, s.browserTabView(tab))
		}
	}
	return result
}

func (s *Server) browserTabView(tab browser.TabInfo) browserTab {
	return browserTab{TabInfo: tab, UserDriving: s.browser.driving[tab.ID] != nil || s.browser.userBusy[tab.ID], AgentActing: s.browser.acting[tab.ID]}
}

func (s *Server) browserTabs(ctx context.Context, link *browser.HostLink) ([]browser.TabInfo, error) {
	var result struct{ Tabs []browser.TabInfo }
	if link == nil {
		return []browser.TabInfo{}, nil
	}
	if err := link.Call(ctx, "tabs.list", struct{}{}, &result); err != nil {
		return nil, browserRPCError(err)
	}
	return result.Tabs, nil
}

func browserRPCError(err error) error {
	var failure *browser.HostError
	if errors.As(err, &failure) {
		return protocol.Reject(failure.Reason, failure.Message)
	}
	return err
}

type browserRPCInput struct {
	ConversationID *string
	TabID          string
	URL            string
	Viewport       *browser.Viewport
	To             json.RawMessage
	ID             string
	Action         string
}

func parseBrowserRPC(method string, raw json.RawMessage) (browserRPCInput, map[string]json.RawMessage, error) {
	var input browserRPCInput
	var issues taskParamIssues
	switch method {
	case "browser.status", "browser.watchAll", "browser.unwatchAll":
		return input, nil, validateEmptyObjectParams(raw)
	case "browser.downloads", "browser.downloadAction":
		fields := issues.params(raw)
		if fields == nil {
			return input, nil, issues.err()
		}
		if method == "browser.downloads" {
			if value, present := fields["conversationId"]; present {
				input.ConversationID = new(issues.format(value, []any{"conversationId"}, taskParamUUID, "uuid"))
			}
			if value, present := fields["tabId"]; present {
				input.TabID = issues.format(value, []any{"tabId"}, taskParamUUID, "uuid")
			}
		} else {
			input.ID = issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
			input.Action = issues.enum(fields["action"], []any{"action"}, []string{"cancel", "open", "reveal"})
		}
		return input, fields, issues.err()
	case "browser.newTab", "browser.closeTab", "browser.watch", "browser.unwatch", "browser.tabs",
		"browser.userNavigate", "browser.userViewport", "browser.handBack", "browser.shareTab",
		"browser.open", "browser.navigate", "browser.setViewport", "browser.close", "browser.switchTab":
		fields := issues.params(raw)
		if fields == nil {
			return input, nil, issues.err()
		}
		switch method {
		case "browser.open", "browser.navigate", "browser.setViewport", "browser.close", "browser.switchTab":
			input.ConversationID = new(issues.format(fields["conversationId"], []any{"conversationId"}, taskParamUUID, "uuid"))
			if method == "browser.open" {
				if value, present := fields["url"]; present {
					input.URL = derefText(issues.text(value, []any{"url"}, 1, 4096, true))
				}
			} else {
				input.TabID = issues.format(fields["tabId"], []any{"tabId"}, taskParamUUID, "uuid")
			}
			if method == "browser.navigate" {
				input.To = issues.browserNavigationTarget(fields["to"])
			}
			if value, present := fields["viewport"]; method == "browser.setViewport" || present && method != "browser.close" {
				input.Viewport = issues.browserViewport(value)
			}
		case "browser.newTab":
			if value, present := fields["conversationId"]; present {
				input.ConversationID = new(issues.format(value, []any{"conversationId"}, taskParamUUID, "uuid"))
			}
			if value, present := fields["url"]; present {
				input.URL = derefText(issues.text(value, []any{"url"}, 1, 4096, true))
			}
		case "browser.closeTab", "browser.userNavigate", "browser.userViewport", "browser.handBack", "browser.shareTab":
			input.TabID = issues.format(fields["tabId"], []any{"tabId"}, taskParamUUID, "uuid")
			switch method {
			case "browser.userNavigate":
				input.To = issues.browserNavigationTarget(fields["to"])
			case "browser.userViewport":
				input.Viewport = issues.browserViewport(fields["viewport"])
			case "browser.shareTab":
				if raw := fields["conversationId"]; string(raw) != "null" {
					input.ConversationID = new(issues.format(raw, []any{"conversationId"}, taskParamUUID, "uuid"))
				}
			}
		default:
			input.ConversationID = new(issues.format(fields["conversationId"], []any{"conversationId"}, taskParamUUID, "uuid"))
		}
		return input, fields, issues.err()
	}
	fields, err := object(raw)
	if err != nil || json.Unmarshal(raw, &input) != nil || input.ConversationID != nil &&
		(len(*input.ConversationID) != 36 || uuid.Validate(*input.ConversationID) != nil) ||
		input.TabID != "" && (len(input.TabID) != 36 || uuid.Validate(input.TabID) != nil) {
		return input, nil, invalid("invalid browser request")
	}
	return input, fields, nil
}

func (issues *taskParamIssues) browserViewport(raw json.RawMessage) *browser.Viewport {
	if string(raw) == "null" {
		return nil
	}
	viewport := issues.object(raw, []any{"viewport"})
	if viewport == nil {
		return nil
	}
	return &browser.Viewport{
		Width:  issues.integer(viewport["width"], []any{"viewport", "width"}, 320, 3840),
		Height: issues.integer(viewport["height"], []any{"viewport", "height"}, 240, 2160),
	}
}

func (issues *taskParamIssues) browserNavigationTarget(raw json.RawMessage) json.RawMessage {
	var addressIssues, historyIssues taskParamIssues
	fields := addressIssues.object(raw, []any{})
	if fields == nil {
		historyIssues = addressIssues
	} else {
		address := addressIssues.text(fields["url"], []any{"url"}, 1, 4096, true)
		if len(addressIssues) == 0 {
			return encodeJSON(map[string]string{"url": *address})
		}
		history := historyIssues.enum(fields["history"], []any{"history"}, []string{"back", "forward", "reload"})
		if len(historyIssues) == 0 {
			return encodeJSON(map[string]string{"history": history})
		}
		if address != nil {
			issues.text(fields["url"], []any{"to", "url"}, 1, 4096, true)
			return nil
		}
	}
	*issues = append(*issues, unionParamIssue{Code: "invalid_union", Errors: []any{addressIssues, historyIssues},
		Path: []any{"to"}, Message: "Invalid input"})
	return nil
}

func usesBrowserTabSubscription(method string) bool {
	switch method {
	case "browser.closeTab", "browser.userNavigate", "browser.userViewport", "browser.handBack", "browser.shareTab":
		return true
	default:
		return false
	}
}

func (s *Server) browserCall(ctx context.Context, client *client, method string, raw json.RawMessage) (any, error) {
	input, fields, err := parseBrowserRPC(method, raw)
	if err != nil {
		return nil, err
	}
	link := s.browserLink()
	switch method {
	case "browser.status":
		status := browserClosed
		if link != nil {
			err = link.Call(ctx, "status", struct{}{}, &status)
		} else {
			status.Message = browserClosedMessage
		}
		return status, browserRPCError(err)
	case "browser.watch", "browser.unwatch", "browser.tabs":
		if method == "browser.unwatch" {
			client.browserViews.Delete(*input.ConversationID)
			return terminalOK, nil
		}
		if method == "browser.watch" {
			client.browserViews.Store(*input.ConversationID, true)
		}
		return s.readBrowserViews(ctx, link, input.ConversationID)
	case "browser.watchAll":
		client.browserViews.Store("", true)
		return s.readBrowserViews(ctx, link, nil)
	case "browser.unwatchAll":
		client.browserViews.Delete("")
		return terminalOK, nil
	}
	_, watchesAll := client.browserViews.Load("")
	if method == "browser.newTab" && !watchesAll {
		_, watching := client.browserViews.Load(derefText(input.ConversationID))
		if input.ConversationID == nil || !watching {
			return nil, protocol.Reject("browser-not-watching", "watch the conversation first")
		}
	}
	isDownloadMethod := method == "browser.downloads" || method == "browser.downloadAction"
	if isDownloadMethod && !watchesAll && (method == "browser.downloadAction" || input.ConversationID == nil) {
		return nil, protocol.Reject("browser-not-watching", "请先打开浏览器面板")
	}
	if input.ConversationID != nil && method != "browser.newTab" && method != "browser.downloads" {
		conversation, err := s.db.Conversation(ctx, *input.ConversationID)
		if err != nil {
			return nil, err
		}
		if method == "browser.shareTab" && conversation.ArchivedAt != nil {
			return nil, protocol.Reject("conversation-archived", "请先恢复会话再共享标签页")
		}
	}
	if method == "browser.shareTab" && !watchesAll {
		return nil, protocol.Reject("browser-not-watching", "请先打开浏览器面板")
	}
	if link == nil {
		if method == "browser.newTab" || method == "browser.open" || isDownloadMethod {
			return nil, protocol.Reject("browser-app-closed", browserClosedMessage)
		}
		if usesBrowserTabSubscription(method) {
			return nil, protocol.Reject("browser-tab-not-found", "标签页已经关闭")
		}
		return nil, protocol.Reject("browser-unavailable", "the browser host is unavailable")
	}
	switch method {
	case "browser.downloads":
		var downloads []browser.Download
		if err := link.Call(ctx, "downloads.list", struct{}{}, &downloads); err != nil {
			return nil, browserRPCError(err)
		}
		visible := make([]browser.Download, 0, len(downloads))
		for _, download := range downloads {
			if (input.ConversationID == nil || download.ConversationID != nil && *input.ConversationID == *download.ConversationID) &&
				(input.TabID == "" || download.TabID == input.TabID) {
				visible = append(visible, download)
			}
		}
		return visible, nil
	case "browser.downloadAction":
		return terminalOK, browserRPCError(link.Call(ctx, "downloads.action", map[string]string{"id": input.ID, "action": input.Action}, nil))
	}
	if method == "browser.open" || method == "browser.newTab" {
		var opened browser.Navigation
		params := map[string]any{"conversationId": input.ConversationID, "viewport": input.Viewport}
		if method == "browser.open" {
			if input.URL != "" {
				params["url"] = input.URL
			}
			if err := link.Call(ctx, "tabs.open", params, &opened); err != nil {
				return nil, browserRPCError(err)
			}
			s.notifyBrowserActivity(*input.ConversationID, opened.Tab.ID)
			return browserNavigation{Navigation: opened, Tab: browserTab{TabInfo: opened.Tab, UserDriving: s.browserDriving(opened.Tab.ID)}}, nil
		}
		if err := link.Call(ctx, "tabs.open", params, &opened); err != nil {
			return nil, browserRPCError(err)
		}
		s.markBrowserDriving(opened.Tab.ID)
		if input.URL != "" {
			args := map[string]any{"tabId": opened.Tab.ID, "to": map[string]string{"url": input.URL}}
			if err := link.Call(ctx, "navigate", args, &opened); err != nil {
				return nil, browserRPCError(err)
			}
		}
		return browserTab{TabInfo: opened.Tab, UserDriving: s.browserDriving(opened.Tab.ID)}, nil
	}
	if input.TabID == "" {
		return nil, invalid("tabId is required")
	}
	tabs, err := s.browserTabs(ctx, link)
	if err != nil {
		return nil, err
	}
	var tab *browser.TabInfo
	for i := range tabs {
		if tabs[i].ID == input.TabID {
			tab = &tabs[i]
			break
		}
	}
	if tab == nil {
		if usesBrowserTabSubscription(method) {
			return nil, protocol.Reject("browser-tab-not-found", "标签页已经关闭")
		}
		if method == "browser.navigate" || method == "browser.setViewport" || method == "browser.close" {
			return nil, protocol.Reject("browser-tab-not-found", "标签页不存在，先用 browser_tabs 看一下")
		}
		return nil, protocol.Reject("browser-tab-not-found", "the browser tab is closed")
	}
	user := false
	switch method {
	case "browser.userNavigate", "browser.userViewport", "browser.userScreenshot", "browser.handBack", "browser.closeTab",
		"browser.shareTab", "browser.userConsole", "browser.capture", "browser.cancelCapture", "browser.devtools":
		user = true
		if !watchesAll {
			switch method {
			case "browser.userConsole", "browser.capture", "browser.cancelCapture", "browser.devtools":
				return nil, protocol.Reject("browser-not-watching", "open the browser panel first")
			}
			_, watching := client.browserViews.Load(derefText(tab.ConversationID))
			if tab.ConversationID == nil || !watching {
				return nil, protocol.Reject("browser-not-watching", "watch the conversation first")
			}
		}
	default:
		if input.ConversationID == nil || tab.ConversationID == nil || *input.ConversationID != *tab.ConversationID {
			return nil, protocol.Reject("browser-tab-not-found", "标签页不存在，先用 browser_tabs 看一下")
		}
		if tab.Debugging {
			return nil, protocol.Reject("browser-debugging", "the user is inspecting the browser tab in DevTools")
		}
		if s.browserDriving(tab.ID) {
			return nil, protocol.Reject("browser-user-driving", "the user is driving the browser tab")
		}
		finish, err := s.startBrowserAction(tab.ID)
		if err != nil {
			return nil, err
		}
		defer finish()
		if method != "browser.close" {
			if !tab.Active || method == "browser.switchTab" {
				var selected browser.TabInfo
				err := link.Call(ctx, "tabs.activate", map[string]string{"conversationId": *input.ConversationID, "tabId": tab.ID}, &selected)
				if err != nil {
					// An older remote desktop can still operate the requested tab by ID.
					hostErr, ok := errors.AsType[*browser.HostError](err)
					if method == "browser.switchTab" || !ok || hostErr.Reason != "unknown-method" {
						return nil, browserRPCError(err)
					}
				} else {
					tab = &selected
				}
			}
			s.notifyBrowserActivity(*input.ConversationID, tab.ID)
			if method == "browser.switchTab" {
				return browserTab{TabInfo: *tab}, nil
			}
		}
	}
	args := map[string]any{"tabId": tab.ID}
	if method == "browser.capture" || method == "browser.shareTab" || method == "browser.devtools" {
		s.browser.mu.Lock()
		if s.browser.acting[tab.ID] || s.browser.userBusy[tab.ID] {
			s.browser.mu.Unlock()
			return nil, protocol.Reject("browser-tab-busy", "the browser tab is already in use")
		}
		if s.browser.userBusy == nil {
			s.browser.userBusy = make(map[string]bool)
		}
		s.browser.userBusy[tab.ID] = true
		s.browser.mu.Unlock()
		s.broadcastBrowserTab(tab.ID)
		defer func() {
			s.browser.mu.Lock()
			delete(s.browser.userBusy, tab.ID)
			s.browser.mu.Unlock()
			s.broadcastBrowserTab(tab.ID)
		}()
	}
	switch method {
	case "browser.navigate", "browser.userNavigate":
		if user {
			s.markBrowserDriving(tab.ID)
		}
		args["to"] = input.To
		if _, specified := fields["viewport"]; !user && specified {
			args["viewport"] = input.Viewport
		}
		var result browser.Navigation
		if err := link.Call(ctx, "navigate", args, &result); err != nil {
			return nil, browserRPCError(err)
		}
		if user {
			return browserTab{TabInfo: result.Tab, UserDriving: s.browserDriving(tab.ID)}, nil
		}
		return browserNavigation{Navigation: result, Tab: browserTab{TabInfo: result.Tab, UserDriving: s.browserDriving(tab.ID)}}, nil
	case "browser.setViewport", "browser.userViewport":
		args["viewport"] = input.Viewport
		if err := link.Call(ctx, "viewport", args, nil); err != nil {
			return nil, browserRPCError(err)
		}
		tab.Viewport = input.Viewport
		return browserTab{TabInfo: *tab, UserDriving: s.browserDriving(tab.ID)}, nil
	case "browser.handBack":
		s.stopBrowserDriving(tab.ID)
		return terminalOK, nil
	case "browser.close", "browser.closeTab":
		return terminalOK, browserRPCError(link.Call(ctx, "tabs.close", args, nil))
	case "browser.shareTab":
		if !tab.UserOwned {
			return nil, protocol.Reject("browser-tab-owned", "只能共享你自己打开的标签页")
		}
		args["conversationId"] = input.ConversationID
		var result browser.TabInfo
		if err := link.Call(ctx, "tabs.share", args, &result); err != nil {
			return nil, browserRPCError(err)
		}
		s.stopBrowserDriving(tab.ID)
		return browserTab{TabInfo: result}, nil
	case "browser.capture":
		var captured *browser.PageContext
		if err := link.Call(ctx, "capture", raw, &captured); err != nil || captured == nil {
			return nil, browserRPCError(err)
		}
		result := map[string]any{"url": captured.URL, "title": captured.Title, "text": captured.Text, "selector": captured.Selector,
			"html": captured.HTML, "styles": captured.Styles}
		if len(captured.JPEG) != 0 {
			image, err := s.attachments.Put(ctx, captured.JPEG, false)
			if err != nil {
				return nil, err
			}
			result["image"] = map[string]any{"id": image.ID, "width": image.Width, "height": image.Height}
		}
		return result, nil
	case "browser.cancelCapture":
		return terminalOK, browserRPCError(link.Call(ctx, "capture.cancel", args, nil))
	case "browser.devtools":
		return terminalOK, browserRPCError(link.Call(ctx, "devtools", args, nil))
	case "browser.snapshot", "browser.click", "browser.type", "browser.press", "browser.hover", "browser.scroll", "browser.select", "browser.wait":
		var result struct {
			Tab      browserTab `json:"tab"`
			Snapshot string     `json:"snapshot"`
		}
		if err := link.Call(ctx, strings.TrimPrefix(method, "browser."), raw, &result); err != nil {
			return nil, browserRPCError(err)
		}
		result.Tab.UserDriving = s.browserDriving(tab.ID)
		return result, nil
	case "browser.upload":
		var upload struct {
			Ref   string
			Files []string
		}
		if json.Unmarshal(raw, &upload) != nil || !browser.ValidRef(upload.Ref) || len(upload.Files) == 0 || len(upload.Files) > 10 {
			return nil, invalid("a browser element reference and one to ten file paths are required")
		}
		files, err := browserUploadFiles(ctx, upload.Files)
		if err != nil {
			return nil, err
		}
		if s.browserDriving(tab.ID) {
			return nil, protocol.Reject("browser-user-driving", "the user is driving the browser tab")
		}
		args["ref"], args["files"] = upload.Ref, files
		var result json.RawMessage
		return &result, browserRPCError(link.Call(ctx, "upload", args, &result))
	case "browser.console", "browser.userConsole":
		var result json.RawMessage
		return &result, browserRPCError(link.Call(ctx, "console", raw, &result))
	case "browser.screenshot", "browser.userScreenshot":
		var frame struct {
			Tab  browser.TabInfo
			JPEG []byte
		}
		var params any = args
		if !user {
			params = raw
		}
		if err := link.Call(ctx, "screenshot", params, &frame); err != nil {
			return nil, browserRPCError(err)
		}
		image, err := s.attachments.Put(ctx, frame.JPEG, false)
		if err != nil || user {
			return image, err
		}
		return map[string]any{
			"tab":   browserTab{TabInfo: frame.Tab, UserDriving: s.browserDriving(tab.ID)},
			"image": chatImage{ID: image.ID, Width: image.Width, Height: image.Height},
		}, nil
	}
	return nil, nil
}

func (s *Server) readBrowserViews(ctx context.Context, link *browser.HostLink, owner *string) ([]browserTab, error) {
	tabs, err := s.browserTabs(ctx, link)
	if err != nil {
		return nil, err
	}
	s.browser.mu.Lock()
	defer s.browser.mu.Unlock()
	return s.browserTabViews(tabs, owner), nil
}
