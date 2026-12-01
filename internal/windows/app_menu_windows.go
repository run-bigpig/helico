package windows

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

func showNativeMenu(window *application.WebviewWindow, visible bool) {
	handle := w32.HWND(uintptr(window.NativeWindow()))
	if handle == 0 || (w32.GetMenu(handle) != 0) == visible {
		return
	}
	if visible {
		window.ShowMenuBar()
	} else {
		window.HideMenuBar()
	}
	w32.DrawMenuBar(handle)
}
