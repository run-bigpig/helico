package browser

import (
	"context"
	"errors"
	"math"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

type SurfaceFrame struct {
	JPEG     []byte   `json:"jpeg"`
	Viewport Viewport `json:"viewport"`
}

type UserInput struct {
	Kind      string  `json:"kind"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	DeltaX    float64 `json:"deltaX"`
	DeltaY    float64 `json:"deltaY"`
	Button    int     `json:"button"`
	Buttons   int64   `json:"buttons"`
	Clicks    int64   `json:"clicks"`
	Modifiers int64   `json:"modifiers"`
	Text      string  `json:"text"`
	Key       string  `json:"key"`
}

func (host *Host) HasTab(id string) bool {
	_, err := host.get(id)
	return err == nil
}

func (host *Host) SurfaceFrame(ctx context.Context, id string, panel Viewport) (SurfaceFrame, error) {
	return host.surfaceFrame(ctx, id, panel, false)
}

func (host *Host) DevToolsFrame(ctx context.Context, id string, panel Viewport) (SurfaceFrame, error) {
	return host.surfaceFrame(ctx, id, panel, true)
}

func (host *Host) surfaceFrame(ctx context.Context, id string, panel Viewport, inspect bool) (SurfaceFrame, error) {
	tab, err := host.get(id)
	if err != nil {
		return SurfaceFrame{}, err
	}
	panel.Width = min(max(panel.Width, 320), 3840)
	panel.Height = min(max(panel.Height, 240), 2160)
	select {
	case tab.actions <- struct{}{}:
		defer func() { <-tab.actions }()
	case <-ctx.Done():
		return SurfaceFrame{}, ctx.Err()
	case <-tab.page.ctx.Done():
		return SurfaceFrame{}, tab.page.ctx.Err()
	}
	host.mu.Lock()
	previous, held := tab.panel, tab.info.Viewport
	debugger := tab.debugger
	detached := host.devToolsWindow != nil
	host.mu.Unlock()
	if inspect || debugger != nil && !detached {
		if debugger == nil {
			return SurfaceFrame{}, errors.New("DevTools is closed")
		}
		if debugger.viewport != panel {
			if err := debugger.tab.Resize(ctx, panel); err != nil {
				return SurfaceFrame{}, err
			}
			debugger.viewport = panel
		}
		data, err := debugger.tab.JPEG(ctx, 82)
		return SurfaceFrame{JPEG: data, Viewport: panel}, err
	}
	if held != nil {
		host.mu.Lock()
		tab.panel = panel
		host.mu.Unlock()
		panel = *held
	} else if previous != panel {
		if err := tab.page.Resize(ctx, panel); err != nil {
			return SurfaceFrame{}, err
		}
		host.mu.Lock()
		tab.panel = panel
		host.mu.Unlock()
	}
	data, err := tab.page.JPEG(ctx, 82)
	return SurfaceFrame{JPEG: data, Viewport: panel}, err
}

func (host *Host) SurfaceInput(ctx context.Context, id string, event UserInput) error {
	return host.surfaceInput(ctx, id, event, false)
}

func (host *Host) DevToolsInput(ctx context.Context, id string, event UserInput) error {
	return host.surfaceInput(ctx, id, event, true)
}

func (host *Host) surfaceInput(ctx context.Context, id string, event UserInput, inspect bool) error {
	tab, err := host.get(id)
	if err != nil {
		return err
	}
	tab.input.Lock()
	defer tab.input.Unlock()
	host.mu.Lock()
	page := tab.page
	if inspect || tab.debugger != nil && host.devToolsWindow == nil {
		if tab.debugger == nil {
			host.mu.Unlock()
			return errors.New("DevTools is closed")
		}
		page = tab.debugger.tab
	}
	host.mu.Unlock()
	// Scroll and pointer release let the user read without taking control of the tab.
	if !inspect && (event.Kind == "down" || event.Kind == "key" || event.Kind == "text") {
		now := time.Now()
		if now.Sub(tab.lastUserInput) >= time.Second {
			tab.lastUserInput = now
			host.wire.Emit(map[string]string{"event": "userInput", "tabId": id})
		}
	}
	switch event.Kind {
	case "text":
		return page.InsertText(ctx, event.Text)
	case "key":
		return page.press(ctx, event.Key, event.Modifiers)
	case "down", "up", "move", "wheel":
		return page.pointer(ctx, event)
	default:
		return errors.New("invalid browser input event")
	}
}

var nonPrintingKeys = map[string]string{
	"Enter": kb.Enter, "Tab": kb.Tab, "Escape": kb.Escape, "Backspace": kb.Backspace, "Delete": kb.Delete,
	"ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight, "ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown,
	"Home": kb.Home, "End": kb.End, "PageUp": kb.PageUp, "PageDown": kb.PageDown,
	"F1": kb.F1, "F2": kb.F2, "F3": kb.F3, "F4": kb.F4, "F5": kb.F5, "F6": kb.F6,
	"F7": kb.F7, "F8": kb.F8, "F9": kb.F9, "F10": kb.F10, "F11": kb.F11, "F12": kb.F12,
}

type wheelParams struct {
	input.DispatchMouseEventParams
	DeltaX float64 `json:"deltaX"`
	DeltaY float64 `json:"deltaY"`
}

var dispatchWheel = cdp.Command[wheelParams, cdp.Empty]{Method: input.CommandDispatchMouseEvent}

func (tab *Tab) press(ctx context.Context, key string, modifiers int64) error {
	if modifiers < 0 || modifiers > 15 || !utf8.ValidString(key) {
		return errors.New("invalid browser key event")
	}
	if known, found := nonPrintingKeys[key]; found {
		key = known
	} else if utf8.RuneCountInString(key) != 1 {
		return errors.New("unrecognized browser key")
	}
	_, err := runTab(ctx, tab, chromedp.KeyEvent(key, chromedp.KeyModifiers(chromedp.Modifier(modifiers))))
	return err
}

func (tab *Tab) pointer(ctx context.Context, event UserInput) error {
	if math.IsNaN(event.X) || math.IsNaN(event.Y) || event.X < 0 || event.Y < 0 || event.X > 3840 || event.Y > 2160 ||
		math.IsNaN(event.DeltaX) || math.IsNaN(event.DeltaY) || math.Abs(event.DeltaX) > 10_000 || math.Abs(event.DeltaY) > 10_000 ||
		event.Modifiers < 0 || event.Modifiers > 15 || event.Buttons < 0 || event.Buttons > 31 {
		return errors.New("invalid browser pointer event")
	}
	params := input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: event.X, Y: event.Y,
		Modifiers: event.Modifiers, Buttons: event.Buttons, DeltaX: event.DeltaX, DeltaY: event.DeltaY}
	switch event.Kind {
	case "down", "up":
		buttons := [...]input.MouseButton{input.MouseButtonLeft, input.MouseButtonMiddle, input.MouseButtonRight, input.MouseButtonBack, input.MouseButtonForward}
		if event.Button < 0 || event.Button >= len(buttons) {
			return errors.New("invalid browser mouse button")
		}
		params.Type = input.DispatchMouseEventTypeMousePressed
		if event.Kind == "up" {
			params.Type = input.DispatchMouseEventTypeMouseReleased
		}
		params.Button, params.ClickCount = buttons[event.Button], min(max(event.Clicks, 1), 3)
	case "wheel":
		params.Type = input.DispatchMouseEventTypeMouseWheel
	}
	_, err := runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (cdp.Empty, error) {
		if event.Kind == "wheel" {
			return cdp.Call(ctx, target, dispatchWheel, wheelParams{params, event.DeltaX, event.DeltaY})
		}
		return cdp.Call(ctx, target, input.DispatchMouseEvent, params)
	})
	return err
}
