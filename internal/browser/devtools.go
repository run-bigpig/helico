package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"strings"
	"time"

	cdpBrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/coder/websocket"
	"github.com/google/uuid"
)

type debuggerView struct {
	tab      *Tab
	viewport Viewport
	close    func()
}

type debuggerFrame struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *debuggerError  `json:"error,omitempty"`
}

type debuggerError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var debuggerDomains = map[string]string{
	"accessibility": "Accessibility", "animation": "Animation", "audits": "Audits", "css": "CSS",
	"debugger": "Debugger", "dom": "DOM", "domdebugger": "DOMDebugger", "domsnapshot": "DOMSnapshot",
	"emulation": "Emulation", "heapprofiler": "HeapProfiler", "inspector": "Inspector", "io": "IO",
	"log": "Log", "network": "Network", "overlay": "Overlay", "page": "Page",
	"performance": "Performance", "profiler": "Profiler", "runtime": "Runtime", "security": "Security",
	"schema": "Schema", "serviceworker": "ServiceWorker",
}

func (host *Host) toggleDevTools(ctx context.Context, tab *hostedTab) error {
	host.mu.Lock()
	current := tab.debugger
	host.mu.Unlock()
	if current != nil {
		host.closeDevTools(tab)
		return nil
	}
	host.cancelCapture(tab)
	view, err := openDebugger(ctx, tab.engine, tab.page)
	if err != nil {
		return err
	}
	host.mu.Lock()
	if host.closing {
		host.mu.Unlock()
		view.close()
		return &HostError{Reason: "browser-unavailable", Message: "the browser host is closing"}
	}
	if host.tabs[tab.page.ID] != tab {
		host.mu.Unlock()
		view.close()
		return &HostError{Reason: "browser-tab-not-found", Message: "the browser tab is closed"}
	}
	tab.debugger, tab.info.Debugging = view, true
	window := host.devToolsWindow
	host.mu.Unlock()
	host.tabsChanged()
	if window != nil {
		window(tab.info.ID, true)
	}
	return nil
}

func (host *Host) closeDevTools(tab *hostedTab) {
	host.mu.Lock()
	current := tab.debugger
	window := host.devToolsWindow
	if current != nil {
		tab.debugger, tab.info.Debugging = nil, false
	}
	host.mu.Unlock()
	if current != nil {
		current.close()
		host.tabsChanged()
		if window != nil {
			window(tab.info.ID, false)
		}
	}
}

func (host *Host) SetDevToolsWindow(show func(string, bool)) {
	host.mu.Lock()
	host.devToolsWindow = show
	host.mu.Unlock()
}

func (host *Host) CloseDevTools(id string) {
	if tab, err := host.get(id); err == nil {
		host.closeDevTools(tab)
	}
}

func openDebugger(ctx context.Context, engine *Engine, inspected *Tab) (*debuggerView, error) {
	original := chromedp.FromContext(inspected.ctx).Target
	debugCtx, detach := chromedp.NewContext(inspected.ctx, chromedp.WithTargetID(original.TargetID), chromedp.WithDetachOnCancel())
	connect, cancel := context.WithTimeout(ctx, 8*time.Second)
	stop := context.AfterFunc(connect, detach)
	err := chromedp.Do(debugCtx)
	stopped := stop()
	cancel()
	if err != nil || !stopped {
		detach()
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, err
	}
	debugTarget := chromedp.FromContext(debugCtx).Target
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		detach()
		return nil, err
	}
	secret := "/devtools/" + uuid.NewString()
	front, err := engine.NewTab(ctx, panelViewport)
	if err != nil {
		_ = listener.Close()
		detach()
		return nil, err
	}
	handler := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != secret || request.Method != http.MethodGet || request.Header.Get("Origin") != "devtools://devtools" {
			http.NotFound(response, request)
			return
		}
		conn, err := websocket.Accept(response, request, &websocket.AcceptOptions{OriginPatterns: []string{"devtools://devtools"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		serveDebugger(debugCtx, conn, debugTarget)
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second}
	go func() { _ = server.Serve(listener) }()
	close := func() {
		_ = server.Close()
		front.Close()
		release, cancel := context.WithTimeout(debugCtx, time.Second)
		defer cancel()
		_ = debugTarget.Call(release, "Debugger.disable", nil, nil)
		detach()
	}
	unregister := context.AfterFunc(inspected.ctx, func() {
		_ = server.Close()
		front.Close()
	})
	address := "devtools://devtools/bundled/inspector.html?ws=" + listener.Addr().String() + secret
	_, err = runTab(ctx, front, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		reply, err := cdp.Call(ctx, target, page.Navigate, page.NavigateParams{URL: address})
		if err == nil && reply.ErrorText != "" {
			err = errors.New(reply.ErrorText)
		}
		return err
	}))
	if err != nil {
		unregister()
		close()
		return nil, err
	}
	return &debuggerView{tab: front, close: func() { unregister(); close() }}, nil
}

func serveDebugger(ctx context.Context, conn *websocket.Conn, inspected *chromedp.Target) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn.SetReadLimit(8 << 20)
	out := make(chan debuggerFrame, 512)
	send := func(frame debuggerFrame) {
		select {
		case out <- frame:
		default:
			cancel()
		}
	}
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-out:
				data, err := json.Marshal(frame)
				if err != nil {
					return
				}
				deadline, stop := context.WithTimeout(ctx, 5*time.Second)
				err = conn.Write(deadline, websocket.MessageText, data)
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	if err := chromedp.Listen(ctx, func(event any) {
		message := reflect.Indirect(reflect.ValueOf(event))
		if !message.IsValid() {
			return
		}
		typ := message.Type()
		_, pkg, _ := strings.Cut(typ.PkgPath(), "/cdproto/")
		domain := debuggerDomains[pkg]
		name, found := strings.CutPrefix(typ.Name(), "Event")
		if !found || domain == "" || name == "" {
			return
		}
		data, err := json.Marshal(event)
		if err == nil {
			send(debuggerFrame{Method: domain + "." + strings.ToLower(name[:1]) + name[1:], Params: data})
		}
	}); err != nil {
		return
	}
	inFlight := make(chan struct{}, 48)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var frame debuggerFrame
		if kind != websocket.MessageText || json.Unmarshal(data, &frame) != nil || frame.ID == 0 || frame.Method == "" {
			continue
		}
		select {
		case inFlight <- struct{}{}:
			go func() {
				defer func() { <-inFlight }()
				reply, event := debuggerCommand(ctx, inspected, frame)
				send(reply)
				if event != nil {
					send(*event)
				}
			}()
		default:
			send(debuggerFrame{ID: frame.ID, SessionID: frame.SessionID, Error: &debuggerError{-32000, "too many DevTools requests"}})
		}
	}
}

func debuggerCommand(ctx context.Context, inspected *chromedp.Target, frame debuggerFrame) (debuggerFrame, *debuggerFrame) {
	reply := debuggerFrame{ID: frame.ID, SessionID: frame.SessionID, Result: json.RawMessage("{}")}
	fail := func(code int, message string) (debuggerFrame, *debuggerFrame) {
		reply.Result, reply.Error = nil, &debuggerError{code, message}
		return reply, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if frame.SessionID == "" {
		switch frame.Method {
		case "Browser.getVersion":
			browser := chromedp.FromContext(ctx).Browser
			version, err := cdp.Call(ctx, browser, cdpBrowser.GetVersion, cdp.Empty{})
			if err != nil {
				return fail(-32000, err.Error())
			}
			reply.Result, _ = json.Marshal(version)
			return reply, nil
		case "Target.getBrowserContexts":
			reply.Result = json.RawMessage(`{"browserContextIds":[]}`)
			return reply, nil
		case "Target.setDiscoverTargets", "Target.setRemoteLocations", "Target.setAutoAttach":
			return reply, nil
		case "Target.getTargets", "Target.getTargetInfo":
			info, err := cdp.Call(ctx, inspected, target.GetTargetInfo, target.GetTargetInfoParams{})
			if err != nil {
				return fail(-32000, err.Error())
			}
			if frame.Method == "Target.getTargets" {
				reply.Result, _ = json.Marshal(map[string]any{"targetInfos": []*target.Info{info.TargetInfo}})
			} else {
				reply.Result, _ = json.Marshal(info)
			}
			return reply, nil
		}
	}
	if frame.SessionID != "" {
		return fail(-32000, "the DevTools session does not own this target")
	}
	domain, _, _ := strings.Cut(frame.Method, ".")
	if debuggerDomains[strings.ToLower(domain)] != domain || domain == "" {
		return fail(-32601, frame.Method+" is unavailable on the inspected tab")
	}
	switch frame.Method {
	case "Network.getAllCookies", "Network.clearBrowserCookies", "Page.close":
		return fail(-32601, "this method requires a browser-wide session")
	}
	var params any
	if len(frame.Params) != 0 {
		params = frame.Params
	}
	if err := inspected.Call(ctx, frame.Method, params, &reply.Result); err != nil {
		return fail(-32000, err.Error())
	}
	return reply, nil
}
