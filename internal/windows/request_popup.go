package windows

import (
	"context"
	"encoding/json"
	"math"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"helico/internal/protocol"
)

const (
	requestPopupName      = "request-popup"
	requestPopupWidth     = 500
	requestPopupWanted    = "helico:request-popup-wanted"
	requestPopupAttention = "helico:request-popup-attention"
	requestPopupGeometry  = "helico:request-popup-geometry"
)

type popupGeometry struct {
	Island bool        `json:"island"`
	Notch  *popupNotch `json:"notch"`
}

type popupNotch struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type popupPlacement struct {
	area     application.Rect
	gap      int
	geometry popupGeometry
}

// RequestPopup owns the native window. State changes run on the application thread.
type RequestPopup struct {
	window    *application.WebviewWindow
	reveal    func(json.RawMessage)
	placement *popupPlacement
	wanted    bool
	always    bool
	ready     bool
	height    float64
	unseen    []string
	pointer   popupPointerTracker
}

func NewRequestPopup(reveal func(json.RawMessage)) *RequestPopup {
	return &RequestPopup{reveal: reveal, unseen: []string{}}
}

func BindRequestPopup(app *application.App, popup *RequestPopup) {
	app.Window.OnCreate(func(created application.Window) {
		main, ok := created.(*application.WebviewWindow)
		if !ok || main.Name() != "main" {
			return
		}
		main.OnWindowEvent(events.Common.WindowFocus, func(*application.WindowEvent) {
			application.InvokeSync(func() {
				// A queued focus event may arrive after the main window was minimized.
				if current, found := app.Window.GetByName("main"); found && current == main && main.IsFocused() && !main.IsMinimised() {
					popup.want(false)
				}
			})
		})
		if runtime.GOOS == "darwin" {
			main.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) {
				if app.Context().Err() == nil {
					application.InvokeSync(popup.close)
				}
			})
		}
	})
	if runtime.GOOS == "darwin" {
		app.Event.OnApplicationEvent(events.Mac.ApplicationDidChangeScreenParameters, func(*application.ApplicationEvent) {
			application.InvokeSync(popup.displaysChanged)
		})
	}
}

func (p *RequestPopup) close() {
	p.stopPointer()
	window := p.window
	p.window, p.placement, p.ready = nil, nil, false
	if window != nil {
		window.Close()
	}
}

func (p *RequestPopup) Want(ctx context.Context, wanted bool) {
	if mainCaller(ctx) {
		application.InvokeSync(func() { p.want(wanted) })
	}
}

func (p *RequestPopup) want(wanted bool) {
	p.wanted = wanted
	if !wanted && !p.always {
		p.hide()
	}
	if wanted {
		p.open()
	}
	p.emit(requestPopupWanted, wanted)
}

func (p *RequestPopup) DefaultMode(ctx context.Context) string {
	if runtime.GOOS != "darwin" || callingWindow(ctx) == nil {
		return "requests"
	}
	return application.InvokeSyncWithResult(func() string {
		if builtin := builtinPopupScreen(application.Get().Screen.GetAll()); builtin != nil && estimatedNotch(builtin.Bounds) != nil {
			return "always"
		}
		return "requests"
	})
}

func (p *RequestPopup) SetMode(ctx context.Context, mode string) {
	if !mainCaller(ctx) || (mode != "requests" && mode != "always") {
		return
	}
	application.InvokeSync(func() {
		always := runtime.GOOS == "darwin" && mode == "always"
		if p.always == always {
			return
		}
		p.always = always
		p.placement = nil
		if !always && !p.wanted {
			p.hide()
			return
		}
		p.open()
		p.reposition()
	})
}

func (p *RequestPopup) SetAttention(ctx context.Context, unseen []string) {
	if !mainCaller(ctx) || len(unseen) > 10_000 {
		return
	}
	application.InvokeSync(func() {
		p.unseen = append([]string{}, unseen...)
		p.emit(requestPopupAttention, p.unseen)
	})
}

func (p *RequestPopup) Ready(ctx context.Context) {
	p.fromPopup(ctx, func() {
		p.ready = true
		p.emit(requestPopupWanted, p.wanted)
		p.emit(requestPopupAttention, p.unseen)
		p.placement = nil
		p.place()
	})
}

func (p *RequestPopup) Layout(ctx context.Context, visible bool, height float64) {
	if math.IsNaN(height) || height < 0 || height > 10_000 {
		return
	}
	p.fromPopup(ctx, func() {
		if !visible || (!p.wanted && !p.always) {
			p.hide()
			return
		}
		p.height = height
		p.window.SetBounds(p.place().bounds(height))
		if !p.window.IsVisible() {
			showPopupInactive(p.window)
		}
		p.trackPointer()
	})
}

func (p *RequestPopup) SetInteractive(ctx context.Context, interactive bool) {
	p.fromPopup(ctx, func() { p.interactive(interactive) })
}

func (p *RequestPopup) OpenTarget(ctx context.Context, target json.RawMessage) {
	var destination struct{ Kind, ID string }
	if json.Unmarshal(target, &destination) != nil {
		return
	}
	if (destination.Kind != "task" && destination.Kind != "conversation") || destination.ID == "" {
		target = nil
	}
	p.fromPopup(ctx, func() {
		p.want(false)
		p.reveal(target)
	})
}

func (p *RequestPopup) fromPopup(ctx context.Context, run func()) {
	if caller := callingWindow(ctx); caller != nil && caller.Name() == requestPopupName {
		application.InvokeSync(func() {
			if p.window == caller {
				run()
			}
		})
	}
}

func (p *RequestPopup) open() {
	if p.window != nil {
		return
	}
	bounds := p.place().bounds(200)
	p.window = newRequestPopupWindow(application.WebviewWindowOptions{
		Name: requestPopupName, Title: protocol.DesktopName, URL: "about:blank",
		Width: bounds.Width, Height: bounds.Height, X: bounds.X, Y: bounds.Y,
		InitialPosition: application.WindowXY, Hidden: true, Frameless: true,
		BackgroundType: application.BackgroundTypeTransparent, DisableResize: true,
		AlwaysOnTop: true, DefaultContextMenuDisabled: true,
		Windows: application.WindowsWindow{Theme: application.Light, HiddenOnTaskbar: true, DisableFramelessWindowDecorations: true},
		Linux:   application.LinuxWindow{WindowIsTranslucent: true},
		Mac: application.MacWindow{
			WindowClass: application.MacWindowClassPanel, WindowLevel: application.MacWindowLevelStatus,
			DisableShadow: true, CornerType: application.MacWindowCornerTypeSquare,
			CollectionBehavior: application.MacWindowCollectionBehaviorCanJoinAllSpaces |
				application.MacWindowCollectionBehaviorFullScreenAuxiliary |
				application.MacWindowCollectionBehaviorIgnoresCycle,
			PanelPreferences: application.MacPanelPreferences{NonActivating: true, FloatingPanel: true, BecomesKeyOnlyIfNeeded: true},
		},
	})
	window := p.window
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		application.InvokeSync(func() {
			if p.window == window {
				p.stopPointer()
				p.window, p.placement, p.ready = nil, nil, false
			}
		})
	})
	window.SetURL("/#request-popup")
}

func (p *RequestPopup) hide() {
	p.interactive(false)
	p.stopPointer()
	p.placement = nil
	if p.window != nil && p.window.IsVisible() {
		p.window.Hide()
	}
}

func (p *RequestPopup) emit(event string, data any) {
	if p.window != nil && p.ready {
		p.window.DispatchWailsEvent(&application.CustomEvent{Name: event, Data: data})
	}
}

func (p *RequestPopup) interactive(value bool) {
	if p.window != nil && p.placement != nil && p.placement.geometry.Island {
		p.window.SetIgnoreMouseEvents(!value)
		if !value && p.window.IsVisible() {
			p.trackPointer()
		}
	}
}

func (p *RequestPopup) place() *popupPlacement {
	if p.placement != nil {
		return p.placement
	}
	app := application.Get()
	display := app.Screen.GetPrimary()
	if p.always {
		if builtin := builtinPopupScreen(app.Screen.GetAll()); builtin != nil {
			display = builtin
		}
	} else if cursor := cursorPopupScreen(); cursor != nil {
		display = cursor
	}
	placement := &popupPlacement{area: application.Rect{Width: 1024, Height: 768}, gap: 4}
	if display != nil {
		placement.area = display.WorkArea
		if runtime.GOOS == "darwin" {
			placement.area, placement.gap = display.Bounds, 0
			placement.geometry.Island = true
			if builtin := builtinPopupScreen([]*application.Screen{display}); builtin != nil {
				placement.geometry.Notch = estimatedNotch(display.Bounds)
			}
		}
	}
	p.placement = placement
	p.emit(requestPopupGeometry, placement.geometry)
	p.interactive(false)
	return placement
}

func (p *RequestPopup) reposition() {
	placement := p.place()
	if p.window != nil && p.window.IsVisible() {
		p.window.SetBounds(placement.bounds(p.height))
	}
}

func (p *RequestPopup) displaysChanged() {
	if p.always && p.window != nil && p.window.IsVisible() {
		p.placement = nil
		p.reposition()
	}
}

func (p popupPlacement) bounds(height float64) application.Rect {
	width := min(requestPopupWidth, p.area.Width)
	return application.Rect{
		X: p.area.X + (p.area.Width-width+1)/2, Y: p.area.Y + p.gap, Width: width,
		Height: min(max(1, p.area.Height*4/5), max(1, int(math.Ceil(height)))),
	}
}

func estimatedNotch(area application.Rect) *popupNotch {
	const width, height = 1512, 982
	if area.Width < 1 || area.Height < 1 || math.Abs(float64(area.Width)/float64(area.Height)-float64(width)/height) > 0.01 {
		return nil
	}
	scale := float64(area.Width) / width
	return &popupNotch{Width: int(math.Round(185 * scale)), Height: int(math.Round(32 * scale))}
}
