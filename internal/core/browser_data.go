package core

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"helico/internal/browser"
	"helico/internal/protocol"
	"helico/internal/store"
)

func normalizeBookmark(item *store.BookmarkFields) bool {
	item.Title, item.URL = strings.TrimSpace(item.Title), strings.TrimSpace(item.URL)
	if textLength(item.Title) > 500 || textLength(item.URL) > 4096 {
		return false
	}
	address, err := url.Parse(item.URL)
	if err != nil || address.Hostname() == "" || address.Scheme != "http" && address.Scheme != "https" {
		return false
	}
	if item.Folder != nil {
		*item.Folder = strings.TrimSpace(*item.Folder)
		if *item.Folder == "" || textLength(*item.Folder) > 500 {
			return false
		}
	}
	return true
}

func parseBookmark(fields map[string]json.RawMessage, issues *taskParamIssues) store.BookmarkFields {
	title := savedText(issues, fields["title"], "title", 0, 500, true)
	address := savedText(issues, fields["url"], "url", 0, 4096, true)
	if address != nil {
		scheme, host, found := strings.Cut(*address, "://")
		first, _ := utf8.DecodeRuneInString(host)
		scheme = strings.ToLower(scheme)
		if !found || (scheme != "http" && scheme != "https") || host == "" || first == '/' || strings.ContainsRune(taskTextWhitespace, first) {
			*issues = append(*issues, taskParamIssue{Code: "custom", Path: []any{"url"}, Message: "not an http(s) URL"})
		}
	}
	folder := savedNullableText(issues, fields["folder"], "folder", 500, true)
	if len(*issues) != 0 {
		return store.BookmarkFields{}
	}
	return store.BookmarkFields{Title: *title, URL: *address, Folder: folder}
}

func (s *Server) bookmarkCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "bookmarks.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.db.Bookmarks(ctx)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	var err error
	var changed bool
	var result any = terminalOK
	switch method {
	case "bookmarks.add":
		bookmark := parseBookmark(fields, &issues)
		if err := issues.err(); err != nil {
			return nil, err
		}
		result, changed, err = s.db.AddBookmark(ctx, bookmark)
	case "bookmarks.import":
		var bookmarks []store.BookmarkFields
		if json.Unmarshal(fields["bookmarks"], &bookmarks) != nil || bookmarks == nil || len(bookmarks) > store.MaxBookmarks {
			return nil, invalid("invalid bookmark list")
		}
		for i := range bookmarks {
			if !normalizeBookmark(&bookmarks[i]) {
				return nil, invalid("invalid bookmark")
			}
		}
		var added int
		added, err = s.db.ImportBookmarks(ctx, bookmarks)
		result, changed = map[string]int{"added": added, "skipped": len(bookmarks) - added}, added > 0
	case "bookmarks.delete":
		id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
		if err := issues.err(); err != nil {
			return nil, err
		}
		changed, err = s.db.DeleteBookmark(ctx, id)
	}
	if err == nil && changed {
		if items, readErr := s.db.Bookmarks(s.ctx); readErr == nil {
			s.broadcast("bookmarks.changed", map[string]any{"bookmarks": items})
		}
	}
	return result, err
}

func (s *Server) browserHistoryCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "browserHistory.search" {
		return s.searchBrowserHistory(ctx, raw)
	}
	var changed bool
	var err error
	switch method {
	case "browserHistory.delete":
		var issues taskParamIssues
		fields := issues.params(raw)
		if fields == nil {
			return nil, issues.err()
		}
		address := savedText(&issues, fields["url"], "url", 0, 4096, false)
		owner := ""
		if value := fields["conversationId"]; taskParamType(value) != "null" {
			owner = issues.format(value, []any{"conversationId"}, taskParamUUID, "uuid")
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		changed, err = s.db.DeleteBrowserVisit(ctx, *address, owner)
	case "browserHistory.clear":
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		changed, err = s.db.ClearBrowserHistory(ctx)
	}
	if err == nil && changed {
		s.broadcast("browserHistory.changed", struct{}{})
	}
	return terminalOK, err
}

func (s *Server) searchBrowserHistory(ctx context.Context, raw json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	var query string
	var agents bool
	order, limit := "recent", 50
	if raw, ok := fields["query"]; ok {
		if value := issues.text(raw, []any{"query"}, 0, 500, false); value != nil {
			query = *value
		}
	}
	if raw, ok := fields["agents"]; ok {
		if value := issues.boolean(raw, []any{"agents"}); value != nil {
			agents = *value
		}
	}
	if raw, ok := fields["order"]; ok {
		order = issues.enum(raw, []any{"order"}, []string{"recent", "frequent"})
	}
	if raw, ok := fields["limit"]; ok {
		limit = int(issues.integer(raw, []any{"limit"}, 1, 200))
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	return s.db.BrowserHistory(ctx, query, agents, order == "frequent", limit)
}

func (s *Server) startBrowserAction(id string) (func(), error) {
	s.browser.mu.Lock()
	if s.browser.driving[id] != nil || s.browser.userBusy[id] || s.browser.acting[id] {
		reason := "browser-tab-busy"
		if s.browser.driving[id] != nil || s.browser.userBusy[id] {
			reason = "browser-user-driving"
		}
		s.browser.mu.Unlock()
		return nil, protocol.Reject(reason, "the browser tab is already in use")
	}
	if s.browser.acting == nil {
		s.browser.acting = make(map[string]bool)
		s.browser.lastActed = make(map[string]time.Time)
	}
	s.browser.acting[id] = true
	s.browser.lastActed[id] = time.Now()
	s.browser.mu.Unlock()
	s.broadcastBrowserTab(id)
	return func() {
		s.browser.mu.Lock()
		delete(s.browser.acting, id)
		s.browser.lastActed[id] = time.Now()
		s.browser.mu.Unlock()
		s.broadcastBrowserTab(id)
	}, nil
}

func (s *Server) recordBrowserHistory(prior, current []browser.TabInfo) {
	known := make(map[string]browser.TabInfo, len(prior))
	for _, tab := range prior {
		known[tab.ID] = tab
	}
	s.browser.mu.Lock()
	owners := make(map[string]string, len(current))
	for _, tab := range current {
		owner := s.browser.historyOwners[tab.ID]
		if tab.URL != known[tab.ID].URL {
			owner = ""
			if tab.ConversationID != nil && (s.browser.acting[tab.ID] || time.Since(s.browser.lastActed[tab.ID]) < 3*time.Second ||
				s.browser.driving[tab.ID] == nil && !tab.UserOwned) {
				owner = *tab.ConversationID
			}
		}
		owners[tab.ID] = owner
	}
	s.browser.historyOwners = owners
	s.browser.mu.Unlock()
	changed := false
	for _, tab := range current {
		previous := known[tab.ID]
		if !strings.HasPrefix(tab.URL, "http://") && !strings.HasPrefix(tab.URL, "https://") {
			continue
		}
		title := tab.Title
		if tab.Loading {
			title = ""
		}
		if tab.URL != previous.URL {
			if err := s.db.RecordBrowserVisit(s.ctx, tab.URL, owners[tab.ID], title); err == nil {
				changed = true
			} else if s.ctx.Err() == nil {
				log.Printf("Record browser visit: %v", err)
			}
		} else if title != "" && (previous.Loading || title != previous.Title) {
			updated, _ := s.db.SetBrowserVisitTitle(s.ctx, tab.URL, owners[tab.ID], title)
			changed = changed || updated
		}
	}
	if changed {
		s.broadcast("browserHistory.changed", struct{}{})
	}
}
