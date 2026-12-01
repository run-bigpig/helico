package desktop

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"helico/internal/browser"
)

type browserSurface struct {
	TabID    string
	Token    string
	DevTools bool
}

type BrowserView struct {
	host      *browser.Host
	mu        sync.Mutex
	surfaces  map[uint]browserSurface
	debuggers map[string]*application.WebviewWindow
}

func NewBrowserView(host *browser.Host) *BrowserView {
	view := &BrowserView{host: host, surfaces: make(map[uint]browserSurface), debuggers: make(map[string]*application.WebviewWindow)}
	if host != nil {
		host.SetDevToolsWindow(view.showDevTools)
	}
	return view
}

func browserWindow(ctx context.Context) *application.WebviewWindow {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window != nil && (window.Name() == "main" || window.Name() == "panel-browser") {
		return window
	}
	return nil
}

func (view *BrowserView) Attach(ctx context.Context, tabID string) (string, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || view.host == nil || !view.host.HasTab(tabID) {
		return "", errors.New("browser tab is unavailable")
	}
	view.mu.Lock()
	debugger := view.debuggers[tabID] == window
	if !debugger && browserWindow(ctx) == nil {
		view.mu.Unlock()
		return "", errors.New("browser tab is unavailable to this window")
	}
	var previousID uint
	var previousToken string
	if !debugger {
		for id, surface := range view.surfaces {
			if !surface.DevTools {
				previousID, previousToken = id, surface.Token
				delete(view.surfaces, id)
				break
			}
		}
	}
	token := uuid.NewString()
	view.surfaces[window.ID()] = browserSurface{TabID: tabID, Token: token, DevTools: debugger}
	view.mu.Unlock()
	if previousToken != "" && previousID != window.ID() {
		if previous, ok := application.Get().Window.GetByID(previousID); ok {
			previous.DispatchWailsEvent(&application.CustomEvent{Name: "helico:browser-surface-revoked", Data: previousToken})
		}
	}
	return token, nil
}

func (view *BrowserView) Detach(ctx context.Context, token string) {
	if window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow); window != nil {
		view.mu.Lock()
		if view.surfaces[window.ID()].Token == token {
			delete(view.surfaces, window.ID())
		}
		view.mu.Unlock()
	}
}

func (view *BrowserView) current(ctx context.Context, token string) (browserSurface, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window != nil && token != "" {
		view.mu.Lock()
		surface := view.surfaces[window.ID()]
		view.mu.Unlock()
		if token == surface.Token {
			return surface, nil
		}
	}
	return browserSurface{}, errors.New("browser view has moved to another window")
}

func (view *BrowserView) Frame(ctx context.Context, token string, viewport browser.Viewport) (browser.SurfaceFrame, error) {
	surface, err := view.current(ctx, token)
	if err != nil {
		return browser.SurfaceFrame{}, err
	}
	if surface.DevTools {
		return view.host.DevToolsFrame(ctx, surface.TabID, viewport)
	}
	return view.host.SurfaceFrame(ctx, surface.TabID, viewport)
}

func (view *BrowserView) Input(ctx context.Context, token string, event browser.UserInput) error {
	surface, err := view.current(ctx, token)
	if err != nil {
		return err
	}
	if surface.DevTools {
		return view.host.DevToolsInput(ctx, surface.TabID, event)
	}
	return view.host.SurfaceInput(ctx, surface.TabID, event)
}

func (view *BrowserView) showDevTools(tabID string, visible bool) {
	application.InvokeAsync(func() {
		view.mu.Lock()
		window := view.debuggers[tabID]
		if !visible {
			delete(view.debuggers, tabID)
			if window != nil {
				delete(view.surfaces, window.ID())
			}
			view.mu.Unlock()
			if window != nil {
				window.Close()
			}
			return
		}
		if window != nil {
			view.mu.Unlock()
			return
		}
		window = application.Get().Window.NewWithOptions(application.WebviewWindowOptions{
			Name: "browser-devtools-" + tabID, Title: "DevTools", URL: "about:blank",
			Width: 1000, Height: 690, MinWidth: 500, MinHeight: 350,
			Windows: application.WindowsWindow{Theme: application.Light},
		})
		view.debuggers[tabID] = window
		view.mu.Unlock()
		window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
			view.mu.Lock()
			current := view.debuggers[tabID] == window
			if current {
				delete(view.debuggers, tabID)
				delete(view.surfaces, window.ID())
			}
			view.mu.Unlock()
			if current {
				go view.host.CloseDevTools(tabID)
			}
		})
		window.SetURL("/#browser-devtools=" + tabID)
	})
}
