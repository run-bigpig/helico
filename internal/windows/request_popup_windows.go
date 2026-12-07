package windows

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

func cursorPopupScreen() *application.Screen {
	x, y, ok := w32.GetCursorPos()
	if !ok {
		return nil
	}
	return application.ScreenNearestPhysicalPoint(application.Point{X: x, Y: y})
}

func builtinPopupScreen([]*application.Screen) *application.Screen { return nil }

func newRequestPopupWindow(options application.WebviewWindowOptions) *application.WebviewWindow {
	return newInactiveFramelessWindow(options)
}

func newInactiveFramelessWindow(options application.WebviewWindowOptions) *application.WebviewWindow {
	// Wails 3.1 activates even a hidden window when applying the frameless layout.
	options.Frameless = false
	options.Windows.DisableMenu = true
	window := application.Get().Window.NewWithOptions(options)
	handle := w32.HWND(uintptr(window.NativeWindow()))
	style := w32.GetWindowLongPtr(handle, w32.GWL_STYLE)
	w32.SetWindowLongPtr(handle, w32.GWL_STYLE, style&^w32.WS_OVERLAPPEDWINDOW)
	w32.SetWindowPos(handle, 0, 0, 0, 0, 0,
		w32.SWP_NOMOVE|w32.SWP_NOSIZE|w32.SWP_NOZORDER|w32.SWP_NOACTIVATE|w32.SWP_FRAMECHANGED)
	return window
}

func showPopupInactive(window *application.WebviewWindow) {
	handle := w32.HWND(uintptr(window.NativeWindow()))
	style := w32.GetWindowLongPtr(handle, w32.GWL_EXSTYLE)
	w32.SetWindowLongPtr(handle, w32.GWL_EXSTYLE, style|w32.WS_EX_NOACTIVATE)
	// Show the HWND without activation before Wails makes the WebView2 surface visible.
	w32.ShowWindow(handle, w32.SW_SHOWNOACTIVATE)
	window.Show()
	// A deliberate click can activate the card to enter a free-form answer.
	w32.SetWindowLongPtr(handle, w32.GWL_EXSTYLE, style)
}
