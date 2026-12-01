//go:build !windows

package windows

import "github.com/wailsapp/wails/v3/pkg/application"

func newRequestPopupWindow(options application.WebviewWindowOptions) *application.WebviewWindow {
	return application.Get().Window.NewWithOptions(options)
}
