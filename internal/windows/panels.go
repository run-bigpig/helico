package windows

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"helico/internal/protocol"
)

var panelKinds = []string{"browser", "files", "terminal", "git"}

const (
	panelWindowsEvent  = "helico:panel-windows"
	panelCommandEvent  = "helico:panel-command"
	panelCloseEvent    = "helico:panel-request-close"
	panelShortcutEvent = "helico:panel-shortcut"
)

type panelCommand struct {
	kind string
	data json.RawMessage
}

type panelState struct {
	window     *application.WebviewWindow
	ready      bool
	closeAsked bool
	pending    []panelCommand
	handoff    map[string]any
}

type panelDelivery struct {
	ID     uint64         `json:"id"`
	Action map[string]any `json:"action"`
}

type Panels struct {
	mu         sync.Mutex
	windows    map[string]*panelState
	deliveries []panelDelivery
	receipts   map[uint64]chan bool
	nextID     uint64
	readyMain  *application.WebviewWindow
	quitting   bool
}

func NewPanels() (*Panels, func()) {
	manager := &Panels{
		windows: make(map[string]*panelState), deliveries: []panelDelivery{}, receipts: make(map[uint64]chan bool),
	}
	return manager, func() {
		manager.mu.Lock()
		manager.quitting = true
		for id, receipt := range manager.receipts {
			receipt <- false
			delete(manager.receipts, id)
		}
		manager.mu.Unlock()
	}
}

func callingWindow(ctx context.Context) *application.WebviewWindow {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	return window
}

func mainCaller(ctx context.Context) bool {
	window := callingWindow(ctx)
	return window != nil && window.Name() == "main"
}

func (p *Panels) owns(ctx context.Context) (string, *panelState) {
	window := callingWindow(ctx)
	for kind, panel := range p.windows {
		if window != nil && window == panel.window {
			return kind, panel
		}
	}
	return "", nil
}

func dispatchPanelEvent(window *application.WebviewWindow, name string, data any) {
	window.DispatchWailsEvent(&application.CustomEvent{Name: name, Data: data})
}

func (p *Panels) announce() {
	if p.readyMain == nil || p.quitting {
		return
	}
	main, found := application.Get().Window.GetByName("main")
	if found && main == p.readyMain {
		open := []string{}
		for _, kind := range panelKinds {
			if p.windows[kind] != nil {
				open = append(open, kind)
			}
		}
		dispatchPanelEvent(p.readyMain, panelWindowsEvent, map[string]any{
			"open": open, "deliveries": p.deliveries,
		})
	}
}

func decodePanelCommand(raw json.RawMessage) (panelCommand, bool) {
	var command struct{ Type string }
	if json.Unmarshal(raw, &command) != nil {
		return panelCommand{}, false
	}
	switch command.Type {
	case "context", "files-state", "select-terminal", "show-git", "focus-address", "focus-conversation",
		"focus-tab", "show-files", "open-file", "reveal-folder":
		return panelCommand{command.Type, raw}, true
	default:
		return panelCommand{}, false
	}
}

func (p *Panels) OpenPanelWindow(ctx context.Context, kind string, raw []json.RawMessage) bool {
	if !mainCaller(ctx) || !slices.Contains(panelKinds, kind) {
		return false
	}
	commands := make([]panelCommand, 0, len(raw))
	for _, value := range raw {
		command, valid := decodePanelCommand(value)
		if !valid {
			return false
		}
		commands = append(commands, command)
	}
	p.mu.Lock()
	if p.quitting {
		p.mu.Unlock()
		return false
	}
	if panel := p.windows[kind]; panel != nil {
		for _, command := range commands {
			panel.send(command)
		}
		window := panel.window
		p.mu.Unlock()
		focusPanel(window)
		return true
	}
	slot := len(p.windows)
	panel := &panelState{pending: commands}
	p.windows[kind] = panel
	p.mu.Unlock()

	app := application.Get()
	bounds := panelBounds(app, callingWindow(ctx), slot)
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "panel-" + kind, Title: protocol.DesktopName, URL: "about:blank",
		X: bounds.X, Y: bounds.Y, Width: bounds.Width, Height: bounds.Height,
		InitialPosition: application.WindowXY, MinWidth: 460, MinHeight: 320,
		Windows: application.WindowsWindow{Theme: application.Light},
	})
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.quitting || panel.handoff != nil {
			return
		}
		event.Cancel()
		if panel.closeAsked {
			return
		}
		panel.closeAsked = true
		if panel.ready {
			dispatchPanelEvent(window, panelCloseEvent, nil)
		}
	})
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.windows[kind] != panel {
			return
		}
		delete(p.windows, kind)
		if panel.handoff != nil {
			p.enqueue(panel.handoff)
		}
		p.announce()
	})
	p.mu.Lock()
	panel.window = window
	p.announce()
	p.mu.Unlock()
	window.SetURL("/#panel-" + kind)
	return true
}

func panelBounds(app *application.App, main *application.WebviewWindow, slot int) application.Rect {
	screen, _ := main.GetScreen()
	target := screen
	other := false
	for _, candidate := range app.Screen.GetAll() {
		if screen == nil || candidate.ID != screen.ID {
			target, other = candidate, screen != nil
			break
		}
	}
	if target == nil {
		return application.Rect{X: 80 + slot*28, Y: 60, Width: 1100, Height: 760}
	}
	area := target.WorkArea
	width, height := min(1100, area.Width), min(760, area.Height)
	offsetX, offsetY := 48, 24
	if other {
		offsetX, offsetY = slot*28, slot*28
	}
	return application.Rect{
		X:     area.X + min(int(math.Round(float64(area.Width-width)/2))+offsetX, area.Width-width),
		Y:     area.Y + min(int(math.Round(float64(area.Height-height)/2))+offsetY, area.Height-height),
		Width: width, Height: height,
	}
}

func focusPanel(window *application.WebviewWindow) {
	if window == nil {
		return
	}
	if window.IsMinimised() {
		window.Restore()
	}
	window.Show()
	window.Focus()
}

func (p *Panels) FocusPanelWindow(ctx context.Context, kind string) {
	if mainCaller(ctx) {
		focusPanel(p.window(kind))
	}
}

func (p *Panels) ClosePanelWindow(ctx context.Context, kind string) {
	if !mainCaller(ctx) {
		return
	}
	if window := p.window(kind); window != nil {
		window.Close()
	}
}

func (p *Panels) window(kind string) *application.WebviewWindow {
	p.mu.Lock()
	defer p.mu.Unlock()
	if panel := p.windows[kind]; panel != nil {
		return panel.window
	}
	return nil
}

func (panel *panelState) send(command panelCommand) {
	if panel.ready {
		dispatchPanelEvent(panel.window, panelCommandEvent, command.data)
	} else {
		panel.pending = append(panel.pending, command)
	}
}

func (p *Panels) SendPanelCommand(ctx context.Context, kind string, raw json.RawMessage) {
	command, allowed := decodePanelCommand(raw)
	if !allowed || !mainCaller(ctx) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if panel := p.windows[kind]; panel != nil {
		panel.send(command)
	}
}

func (p *Panels) PanelHostReady(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if mainCaller(ctx) {
		if current, found := application.Get().Window.GetByName("main"); found && current == callingWindow(ctx) {
			p.readyMain = callingWindow(ctx)
			p.announce()
		}
		return
	}
	_, panel := p.owns(ctx)
	if panel == nil {
		return
	}
	panel.ready = true
	latest := map[string]int{}
	for i, command := range panel.pending {
		switch command.kind {
		case "context", "files-state", "select-terminal", "show-git":
			latest[command.kind] = i
		}
	}
	for _, kind := range []string{"context", "files-state", "select-terminal", "show-git"} {
		if i, found := latest[kind]; found {
			panel.send(panel.pending[i])
		}
	}
	for _, command := range panel.pending {
		if _, coalesced := latest[command.kind]; !coalesced {
			panel.send(command)
		}
	}
	panel.pending = nil
	if panel.closeAsked {
		dispatchPanelEvent(panel.window, panelCloseEvent, nil)
	}
}

func (p *Panels) handoff(ctx context.Context, raw json.RawMessage, docked bool) {
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil || data == nil || data["context"] == nil {
		return
	}
	p.mu.Lock()
	kind, panel := p.owns(ctx)
	var target string
	if docked {
		_ = json.Unmarshal(data["docked"], &target)
	}
	if panel == nil || panel.handoff != nil || docked && target != kind {
		p.mu.Unlock()
		return
	}
	panel.handoff = map[string]any{"type": "handoff", "kind": kind, "docked": docked, "handoff": raw}
	window := panel.window
	p.mu.Unlock()
	window.Close()
	if docked {
		if main, found := application.Get().Window.GetByName("main"); found {
			focusPanel(main.(*application.WebviewWindow))
		}
	}
}

func (p *Panels) DockPanelWindow(ctx context.Context, value json.RawMessage) {
	p.handoff(ctx, value, true)
}

func (p *Panels) HidePanelWindow(ctx context.Context, value json.RawMessage) {
	p.handoff(ctx, value, false)
}

func (p *Panels) enqueue(action map[string]any) uint64 {
	p.nextID++
	p.deliveries = append(p.deliveries, panelDelivery{ID: p.nextID, Action: action})
	return p.nextID
}

func (p *Panels) PanelReceipt(ctx context.Context, id uint64, accepted bool) {
	if !mainCaller(ctx) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if callingWindow(ctx) != p.readyMain {
		return
	}
	p.deliveries = slices.DeleteFunc(p.deliveries, func(delivery panelDelivery) bool { return delivery.ID == id })
	if receipt := p.receipts[id]; receipt != nil {
		receipt <- accepted
		delete(p.receipts, id)
	}
}

func (p *Panels) deliver(ctx context.Context, kind string, data map[string]any) bool {
	if data == nil {
		return false
	}
	data["type"] = kind
	p.mu.Lock()
	if _, panel := p.owns(ctx); panel == nil || p.quitting {
		p.mu.Unlock()
		return false
	}
	id := p.enqueue(data)
	receipt := make(chan bool, 1)
	p.receipts[id] = receipt
	p.announce()
	p.mu.Unlock()
	select {
	case accepted := <-receipt:
		return accepted
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.receipts, id)
		p.mu.Unlock()
		return false
	}
}

func (p *Panels) SendPanelQuote(ctx context.Context, value json.RawMessage) bool {
	return p.deliver(ctx, "quote", decodePanelQuote(value))
}

func (p *Panels) SendPanelBrowserContext(ctx context.Context, value json.RawMessage) bool {
	return p.deliver(ctx, "browser-context", decodePanelBrowserContext(value))
}

func (p *Panels) ForwardPanelShortcut(ctx context.Context, value json.RawMessage) {
	shortcut := decodePanelShortcut(value)
	if shortcut == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, panel := p.owns(ctx); panel != nil && p.readyMain != nil && !p.quitting {
		if main, found := application.Get().Window.GetByName("main"); found && main == p.readyMain {
			dispatchPanelEvent(p.readyMain, panelShortcutEvent, shortcut)
		}
	}
}
