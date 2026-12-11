package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
	"helico/internal/protocol"
)

var panelViewport = Viewport{Width: 1280, Height: 800}

type Status struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Running bool   `json:"running"`
}

type TabInfo struct {
	ID             string    `json:"id"`
	ConversationID *string   `json:"conversationId"`
	UserOwned      bool      `json:"userOwned"`
	URL            string    `json:"url"`
	Title          string    `json:"title"`
	Loading        bool      `json:"loading"`
	Active         bool      `json:"active"`
	Debugging      bool      `json:"debugging"`
	Viewport       *Viewport `json:"viewport"`
	CreatedAt      int64     `json:"createdAt"`
}

type Navigation struct {
	Tab      TabInfo `json:"tab"`
	Outcome  string  `json:"outcome"`
	Snapshot *string `json:"snapshot"`
}

type HostCheck struct {
	Event          string  `json:"event"`
	CheckID        string  `json:"checkId"`
	TabID          string  `json:"tabId"`
	ConversationID *string `json:"conversationId"`
	Host           string  `json:"host"`
	URL            string  `json:"url"`
}

type hostedTab struct {
	page          *Tab
	engine        *Engine
	info          TabInfo
	actions       chan struct{}
	closed        bool
	input         sync.Mutex
	lastUserInput time.Time
	blocked       string
	panel         Viewport
	cleared       string
	captureCancel context.CancelFunc
	pluginKey     string
	debugger      *debuggerView
}

type Host struct {
	ctx            context.Context
	cancel         context.CancelFunc
	wire           *WireHost
	executable     string
	proxy          string
	profile        string
	mu             sync.Mutex
	engine         *Engine
	tabs           map[string]*hostedTab
	checks         map[string]chan bool
	frames         map[cdp.FrameID]*hostedTab
	downloads      *downloadManager
	plugins        map[string]*pluginPartition
	plugHTTP       http.RoundTripper
	engineOpts     []chromedp.ExecAllocatorOption
	devToolsWindow func(string, bool)
	status         Status
	closeOnce      sync.Once
	closing        bool
	wireReady      chan struct{}
}

type HostOptions struct {
	EndpointFile    string
	Proxy           string
	Downloads       DownloadOptions
	pluginTransport http.RoundTripper
	engineOptions   []chromedp.ExecAllocatorOption
}

func StartHost(parent context.Context, home, executable string, options HostOptions) (*Host, error) {
	ctx, cancel := context.WithCancel(parent)
	if executable == "" {
		executable = findChromium()
	}
	status := Status{State: "ready", Running: true}
	if executable == "" {
		status = Status{State: "error", Running: true, Message: "Chromium is unavailable"}
	}
	host := &Host{ctx: ctx, cancel: cancel, executable: executable, proxy: options.Proxy, profile: filepath.Join(home, "browser", "chromium"),
		tabs: make(map[string]*hostedTab), frames: make(map[cdp.FrameID]*hostedTab), checks: make(map[string]chan bool),
		status: status, wireReady: make(chan struct{}), plugins: make(map[string]*pluginPartition),
		plugHTTP: options.pluginTransport, engineOpts: options.engineOptions}
	host.downloads = &downloadManager{host: host, options: options.Downloads, records: make(map[string]*Download)}
	endpointFile := options.EndpointFile
	if endpointFile == "" {
		endpointFile = HostFile(home)
	}
	wire, err := ListenHost(ctx, endpointFile, host.call)
	if err != nil {
		cancel()
		return nil, err
	}
	host.wire = wire
	close(host.wireReady)
	return host, nil
}

func (host *Host) Endpoint() HostEndpoint { return host.wire.endpoint }

func findChromium() string {
	var candidates []string
	if app, err := os.Executable(); err == nil {
		dir := filepath.Join(filepath.Dir(app), "chromium")
		switch runtime.GOOS {
		case "windows":
			candidates = append(candidates, filepath.Join(dir, "chrome.exe"))
		case "darwin":
			candidates = append(candidates, filepath.Join(filepath.Dir(app), "..", "Frameworks", "Chromium.app", "Contents", "MacOS", "Chromium"))
		default:
			candidates = append(candidates, filepath.Join(dir, "chrome"))
		}
	}
	switch runtime.GOOS {
	case "windows":
		for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
			if dir := os.Getenv(key); filepath.IsAbs(dir) {
				candidates = append(candidates, filepath.Join(dir, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(dir, "Microsoft", "Edge", "Application", "msedge.exe"))
			}
		}
	case "darwin":
		for _, name := range []string{"Chromium", "Google Chrome", "Microsoft Edge"} {
			candidates = append(candidates, filepath.Join("/Applications", name+".app", "Contents", "MacOS", name))
		}
	default:
		for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "microsoft-edge"} {
			if found, err := exec.LookPath(name); err == nil {
				candidates = append(candidates, found)
			}
		}
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); filepath.IsAbs(candidate) && err == nil && info.Mode().IsRegular() {
			return filepath.Clean(candidate)
		}
	}
	return ""
}

func (host *Host) Close() {
	host.closeOnce.Do(func() {
		host.mu.Lock()
		host.closing = true
		engine := host.engine
		partitions := host.plugins
		host.plugins = nil
		host.tabs = make(map[string]*hostedTab)
		host.engine = nil
		host.mu.Unlock()
		if engine != nil {
			_ = engine.Close()
		}
		var closing sync.WaitGroup
		for _, partition := range partitions {
			closing.Go(partition.close)
		}
		closing.Wait()
		host.wire.Close()
		host.cancel()
		host.downloads.close()
	})
}

func (host *Host) chromium() (*Engine, error) {
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.engine != nil && host.engine.ctx.Err() == nil {
		return host.engine, nil
	}
	if host.closing || host.ctx.Err() != nil || host.executable == "" {
		return nil, &HostError{Reason: "browser-unavailable", Message: "Chromium is unavailable"}
	}
	engine, err := openEngine(host.ctx, host.executable, host.profile, host.proxy, host.engineOpts...)
	if err != nil {
		host.status = Status{State: "error", Running: true, Message: "Chromium could not start"}
	} else {
		host.engine = engine
		host.status = Status{State: "ready", Running: true}
		if host.downloads.options.Directory != "" {
			if err := host.downloads.attach(engine); err != nil {
				log.Printf("Browser downloads: %v", err)
			}
		}
	}
	host.wire.Emit(map[string]any{"event": "status", "status": host.status})
	return engine, err
}

func (host *Host) list() []TabInfo {
	host.mu.Lock()
	defer host.mu.Unlock()
	result := make([]TabInfo, 0, len(host.tabs))
	for _, tab := range host.tabs {
		result = append(result, tab.info)
	}
	slices.SortFunc(result, func(a, b TabInfo) int {
		return compareTabs(a, b)
	})
	return result
}

func compareTabs(info, other TabInfo) int {
	if info.CreatedAt == other.CreatedAt {
		return strings.Compare(info.ID, other.ID)
	}
	return cmp.Compare(info.CreatedAt, other.CreatedAt)
}

func (host *Host) tabsChanged() { host.wire.Emit(map[string]any{"event": "tabs", "tabs": host.list()}) }

func (host *Host) open(ctx context.Context, conversation *string, address string, viewport *Viewport) (Navigation, error) {
	engine, err := host.chromium()
	if err != nil {
		return Navigation{}, err
	}
	return host.openTab(ctx, engine, conversation, address, viewport, "")
}

func (host *Host) openTab(ctx context.Context, engine *Engine, conversation *string, address string, viewport *Viewport, pluginKey string) (Navigation, error) {
	view := panelViewport
	if viewport != nil {
		view = *viewport
	}
	page, err := engine.NewTab(ctx, view)
	if err != nil {
		return Navigation{}, err
	}
	tab := &hostedTab{page: page, engine: engine, panel: panelViewport, actions: make(chan struct{}, 1), pluginKey: pluginKey,
		info: TabInfo{ID: page.ID, ConversationID: conversation, UserOwned: conversation == nil && pluginKey == "", URL: "about:blank", Viewport: viewport, CreatedAt: time.Now().UnixMilli()}}
	pageChanged := make(chan struct{}, 1)
	if err := page.installNavigationGate(ctx, func(ctx context.Context, address *url.URL) bool {
		host.mu.Lock()
		cleared := strings.EqualFold(tab.cleared, address.Hostname())
		if cleared {
			tab.cleared = ""
		}
		host.mu.Unlock()
		if cleared {
			return true
		}
		outcome := host.checkNavigation(ctx, tab, address)
		if outcome != "done" {
			host.mu.Lock()
			tab.blocked = outcome
			host.mu.Unlock()
		}
		return outcome == "done"
	}, func() {
		select {
		case pageChanged <- struct{}{}:
		default:
		}
	}, func(id cdp.FrameID, attached bool) {
		host.mu.Lock()
		defer host.mu.Unlock()
		if attached && !host.closing && !tab.closed {
			host.frames[id] = tab
		} else if host.frames[id] == tab {
			delete(host.frames, id)
		}
	}); err != nil {
		host.closeTab(tab)
		return Navigation{}, err
	}
	host.mu.Lock()
	if host.closing || host.ctx.Err() != nil || engine.ctx.Err() != nil {
		host.mu.Unlock()
		host.closeTab(tab)
		return Navigation{}, &HostError{Reason: "browser-unavailable", Message: "the browser host is closing"}
	}
	host.tabs[page.ID] = tab
	host.activate(tab)
	host.mu.Unlock()
	tab.actions <- struct{}{}
	defer func() { <-tab.actions }()
	go host.observePage(tab, pageChanged)
	host.tabsChanged()
	if address == "" || address == "about:blank" {
		return Navigation{Tab: host.tabInfo(tab), Outcome: "done"}, nil
	}
	return host.navigate(ctx, tab, address, "")
}

func (host *Host) observePage(tab *hostedTab, changed <-chan struct{}) {
	ctx := tab.page.ctx
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
		select {
		case <-ctx.Done():
			return
		case tab.actions <- struct{}{}:
		}
		host.refreshPage(ctx, tab)
		<-tab.actions
	}
}

func (host *Host) refreshPage(ctx context.Context, tab *hostedTab) {
	if host.tabInfo(tab).Debugging {
		return
	}
	address, title, err := tab.page.metadata(ctx)
	if err != nil {
		return
	}
	if _, err := navigationURL(address); err != nil {
		return
	}
	host.mu.Lock()
	changed := host.tabs[tab.page.ID] == tab && (tab.info.URL != address || tab.info.Title != title)
	if changed {
		tab.info.URL, tab.info.Title = address, title
	}
	host.mu.Unlock()
	if changed {
		host.tabsChanged()
	}
}

func (host *Host) tabInfo(tab *hostedTab) TabInfo {
	host.mu.Lock()
	defer host.mu.Unlock()
	return tab.info
}

func sameConversation(left, right *string) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func (host *Host) activate(tab *hostedTab) {
	for _, other := range host.tabs {
		if sameConversation(other.info.ConversationID, tab.info.ConversationID) {
			other.info.Active = other == tab
		}
	}
}

func (host *Host) get(id string) (*hostedTab, error) {
	if len(id) != 36 || uuid.Validate(id) != nil {
		return nil, &HostError{Reason: "invalid-params", Message: "invalid tab ID"}
	}
	host.mu.Lock()
	tab := host.tabs[id]
	host.mu.Unlock()
	if tab == nil {
		return nil, &HostError{Reason: "browser-tab-not-found", Message: "标签页不存在"}
	}
	return tab, nil
}

func (host *Host) closeTab(tab *hostedTab) {
	host.mu.Lock()
	if tab.closed {
		host.mu.Unlock()
		return
	}
	tab.closed = true
	delete(host.tabs, tab.page.ID)
	for id, owner := range host.frames {
		if owner == tab {
			delete(host.frames, id)
		}
	}
	if tab.info.Active {
		var newest *hostedTab
		for _, candidate := range host.tabs {
			if sameConversation(candidate.info.ConversationID, tab.info.ConversationID) &&
				(newest == nil || compareTabs(candidate.info, newest.info) > 0) {
				newest = candidate
			}
		}
		if newest != nil {
			host.activate(newest)
		}
	}
	host.mu.Unlock()
	host.closeDevTools(tab)
	tab.page.Close()
	host.tabsChanged()
}

func (host *Host) checkNavigation(ctx context.Context, tab *hostedTab, address *url.URL) string {
	decision := make(chan bool, 1)
	id := uuid.NewString()
	host.mu.Lock()
	host.checks[id] = decision
	event := HostCheck{Event: "hostCheck", CheckID: id, TabID: tab.page.ID, ConversationID: tab.info.ConversationID, Host: address.Hostname(), URL: address.String()}
	host.mu.Unlock()
	host.wire.Emit(event)
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	outcome := "awaiting-host"
	select {
	case <-ctx.Done():
	case <-timer.C:
	case allowed := <-decision:
		if allowed {
			outcome = "done"
		} else {
			outcome = "denied"
		}
	}
	host.mu.Lock()
	delete(host.checks, id)
	host.mu.Unlock()
	return outcome
}

func (host *Host) resolve(check string, allow bool) {
	host.mu.Lock()
	defer host.mu.Unlock()
	if waiting := host.checks[check]; waiting != nil {
		select {
		case waiting <- allow:
		default:
		}
	}
}

func (host *Host) navigate(ctx context.Context, tab *hostedTab, address, history string) (Navigation, error) {
	var target *url.URL
	var entry *page.NavigationEntry
	var err error
	if address != "" {
		address = normalizeURL(address)
		target, err = navigationURL(address)
		if err != nil {
			return Navigation{}, err
		}
	} else if history != "reload" {
		entry, err = tab.page.historyEntry(ctx, history)
		if err != nil {
			return Navigation{}, err
		}
		if entry != nil {
			target, err = url.Parse(entry.URL)
			if err != nil {
				return Navigation{}, err
			}
		}
	}
	var hostname string
	if target != nil && (target.Scheme == "http" || target.Scheme == "https") {
		hostname = target.Hostname()
		if hostname != "" && !localHost(hostname) {
			if outcome := host.checkNavigation(ctx, tab, target); outcome != "done" {
				return Navigation{Tab: host.tabInfo(tab), Outcome: outcome}, nil
			}
		}
	}
	host.mu.Lock()
	tab.info.Loading, tab.blocked, tab.cleared = true, "", hostname
	host.activate(tab)
	host.mu.Unlock()
	host.tabsChanged()
	if address != "" {
		err = tab.page.Navigate(ctx, address)
	} else if entry != nil {
		err = tab.page.navigateToHistoryEntry(ctx, entry.ID)
	} else if history == "reload" {
		err = tab.page.History(ctx, history)
	}
	var display, title string
	if err == nil {
		display, title, _ = tab.page.metadata(ctx)
	}
	host.mu.Lock()
	tab.info.Loading, tab.cleared = false, ""
	if display != "" && tab.blocked == "" {
		tab.info.URL, tab.info.Title = display, title
	}
	info, outcome := tab.info, tab.blocked
	host.mu.Unlock()
	host.tabsChanged()
	if outcome != "" {
		return Navigation{Tab: info, Outcome: outcome}, nil
	}
	if err != nil {
		return Navigation{}, err
	}
	snapshot, err := tab.page.snapshotText(ctx)
	return Navigation{Tab: info, Outcome: "done", Snapshot: &snapshot}, err
}

func (tab *Tab) metadata(ctx context.Context) (string, string, error) {
	data, err := runTab(ctx, tab, chromedp.Evaluate[[2]string](
		`[location.href, document.title]`,
	))
	return data[0], protocol.ClipText(data[1], 500), err
}

func normalizeURL(address string) string {
	address = strings.TrimSpace(address)
	lower := strings.ToLower(address)
	if strings.Contains(lower, "://") || lower == "about:blank" {
		return address
	}
	if scheme, err := url.Parse("http://" + address); err == nil && localHost(scheme.Hostname()) {
		return scheme.String()
	}
	return "https://" + address
}

func localHost(host string) bool {
	host = strings.ToLower(host)
	switch host {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0":
		return true
	}
	return strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".test")
}

type hostInput struct {
	TabID           string
	ConversationID  *string
	URL             string
	Viewport        *Viewport
	To              struct{ URL, History string }
	CheckID         string
	Allow           *bool
	FullPage        bool
	SinceNavigation bool
	RequestID       string
	Mode            string
	Accent          string
	Files           []UploadFile
	ID              string
	Action          string
	actionInput
}

func emptyHostParams(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var received string
	switch raw[0] {
	case '{', 'n':
		return nil
	case '[':
		received = "array"
	case '"':
		received = "string"
	case 't', 'f':
		received = "boolean"
	default:
		received = "number"
	}
	message := fmt.Sprintf(`[
  {
    "expected": "object",
    "code": "invalid_type",
    "path": [],
    "message": "Invalid input: expected object, received %s"
  }
]`, received)
	return &HostError{Reason: "invalid-params", Message: message}
}

func (host *Host) call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	select {
	case <-host.wireReady:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	switch method {
	case "status", "tabs.list", "downloads.list":
		if err := emptyHostParams(raw); err != nil {
			return nil, err
		}
		switch method {
		case "status":
			host.mu.Lock()
			defer host.mu.Unlock()
			return host.status, nil
		case "tabs.list":
			return map[string][]TabInfo{"tabs": host.list()}, nil
		default:
			return host.downloads.list(), nil
		}
	}
	invalid := func() (any, error) {
		return nil, &HostError{Reason: "invalid-params", Message: "invalid browser host request"}
	}
	ok := map[string]bool{"ok": true}
	var input hostInput
	if len(raw) != 0 && json.Unmarshal(raw, &input) != nil || input.ConversationID != nil &&
		(len(*input.ConversationID) != 36 || uuid.Validate(*input.ConversationID) != nil) || input.Viewport != nil && !input.Viewport.valid() {
		return invalid()
	}
	switch method {
	case "plugin.session":
		return host.pluginSession(ctx, raw)
	case "downloads.action":
		if len(input.ID) != 36 || uuid.Validate(input.ID) != nil {
			return invalid()
		}
		return ok, host.downloads.action(ctx, input.ID, input.Action)
	case "capture", "capture.cancel":
		tab, err := host.get(input.TabID)
		if err != nil {
			return nil, err
		}
		if method == "capture.cancel" {
			host.cancelCapture(tab)
			return ok, nil
		}
		return host.capture(ctx, tab, input.Mode, input.Accent)
	case "tabs.open":
		return host.open(ctx, input.ConversationID, input.URL, input.Viewport)
	case "tabs.close":
		tab, err := host.get(input.TabID)
		if err != nil {
			return nil, err
		}
		// Closing the page cancels navigation and rendering work that may be in progress.
		host.closeTab(tab)
		return ok, nil
	case "tabs.closeAll":
		if input.ConversationID == nil {
			return invalid()
		}
		for _, info := range host.list() {
			if !sameConversation(info.ConversationID, input.ConversationID) {
				continue
			}
			if tab, err := host.get(info.ID); err == nil {
				if info.UserOwned {
					_, _ = host.share(tab, nil)
				} else {
					host.closeTab(tab)
				}
			}
		}
		return ok, nil
	case "host.resolve":
		if input.Allow == nil || input.CheckID == "" {
			return invalid()
		}
		host.resolve(input.CheckID, *input.Allow)
		return ok, nil
	case "shutdown":
		time.AfterFunc(100*time.Millisecond, host.Close)
		return ok, nil
	case "tabs.activate", "tabs.share", "navigate", "viewport", "snapshot", "screenshot",
		"click", "type", "press", "hover", "scroll", "select", "wait", "console", "upload", "devtools":
		tab, err := host.get(input.TabID)
		if err != nil {
			return nil, err
		}
		select {
		case tab.actions <- struct{}{}:
			defer func() { <-tab.actions }()
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tab.page.ctx.Done():
			return nil, errors.New("the browser tab is closed")
		}
		switch method {
		case "tabs.activate":
			host.mu.Lock()
			if host.tabs[input.TabID] != tab || input.ConversationID == nil || !sameConversation(input.ConversationID, tab.info.ConversationID) {
				host.mu.Unlock()
				return nil, &HostError{Reason: "browser-tab-not-found", Message: "标签页不存在"}
			}
			changed := !tab.info.Active
			host.activate(tab)
			info := tab.info
			host.mu.Unlock()
			if changed {
				host.tabsChanged()
			}
			return info, nil
		case "devtools":
			return ok, host.toggleDevTools(ctx, tab)
		case "tabs.share":
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || fields["conversationId"] == nil {
				return invalid()
			}
			return host.share(tab, input.ConversationID)
		case "navigate":
			if (input.To.URL == "") == (input.To.History == "") {
				return invalid()
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return invalid()
			}
			if _, present := fields["viewport"]; present {
				if err := host.resize(ctx, tab, input.Viewport); err != nil {
					return nil, err
				}
			}
			return host.navigate(ctx, tab, input.To.URL, input.To.History)
		case "viewport":
			return ok, host.resize(ctx, tab, input.Viewport)
		case "snapshot":
			snapshot, err := tab.page.snapshotText(ctx)
			return map[string]any{"tab": host.tabInfo(tab), "snapshot": snapshot}, err
		case "screenshot":
			jpeg, err := tab.page.screenshot(ctx, input.FullPage, input.Ref)
			return map[string]any{"tab": host.tabInfo(tab), "jpeg": jpeg}, err
		case "console":
			if len(input.RequestID) > 80 {
				return invalid()
			}
			return tab.page.console(ctx, input.SinceNavigation, input.RequestID)
		default:
			if method == "upload" {
				tab.input.Lock()
				err = tab.page.upload(ctx, input.Ref, input.Files)
				tab.input.Unlock()
			} else {
				err = tab.page.perform(ctx, method, input.actionInput)
			}
			if err != nil {
				return nil, err
			}
			if info := host.tabInfo(tab); !info.Active {
				host.mu.Lock()
				host.activate(tab)
				host.mu.Unlock()
				host.tabsChanged()
			}
			snapshot, err := tab.page.snapshotText(ctx)
			return map[string]any{"tab": host.tabInfo(tab), "snapshot": snapshot}, err
		}
	}
	return nil, &HostError{Reason: "unknown-method", Message: fmt.Sprintf("unknown method %s", method)}
}

func (host *Host) share(tab *hostedTab, conversation *string) (TabInfo, error) {
	host.mu.Lock()
	if host.tabs[tab.page.ID] != tab {
		host.mu.Unlock()
		return TabInfo{}, &HostError{Reason: "browser-tab-not-found", Message: "the browser tab is closed"}
	}
	if !tab.info.UserOwned {
		host.mu.Unlock()
		return TabInfo{}, &HostError{Reason: "browser-tab-owned", Message: "only user-owned tabs can be shared"}
	}
	previous := tab.info.ConversationID
	wasActive := tab.info.Active
	if tab.captureCancel != nil {
		tab.captureCancel()
	}
	tab.info.ConversationID = conversation
	if wasActive && !sameConversation(previous, conversation) {
		var first *hostedTab
		for _, candidate := range host.tabs {
			if sameConversation(candidate.info.ConversationID, previous) &&
				(first == nil || compareTabs(candidate.info, first.info) < 0) {
				first = candidate
			}
		}
		if first != nil {
			host.activate(first)
		}
	}
	host.activate(tab)
	info := tab.info
	host.mu.Unlock()
	host.tabsChanged()
	return info, nil
}

func (host *Host) resize(ctx context.Context, tab *hostedTab, held *Viewport) error {
	host.mu.Lock()
	view := tab.panel
	host.mu.Unlock()
	if held != nil {
		view = *held
	}
	if err := tab.page.Resize(ctx, view); err != nil {
		return err
	}
	host.mu.Lock()
	tab.info.Viewport = held
	host.mu.Unlock()
	host.tabsChanged()
	return nil
}
