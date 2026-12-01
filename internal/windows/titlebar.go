package windows

import (
	"context"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type TitleBar struct {
	compact bool // Accessed on the macOS main thread.
}

func (t *TitleBar) Compact(ctx context.Context, compact bool) {
	if mainCaller(ctx) {
		t.setCompact(callingWindow(ctx), compact)
	}
}

func (t *TitleBar) Fullscreen(ctx context.Context) *bool {
	if !mainCaller(ctx) {
		return nil
	}
	full := callingWindow(ctx).IsFullscreen()
	return &full
}

func BindMainTitleBar(window *application.WebviewWindow, titleBar *TitleBar) {
	titleBar.bindNative(window)
	publishFullscreen := func(*application.WindowEvent) {
		// Wails dispatches window callbacks concurrently. Read and send the current
		// state on the UI thread so a late callback cannot replay an old transition.
		application.InvokeSync(func() {
			window.DispatchWailsEvent(&application.CustomEvent{Name: "helico:fullscreen", Data: window.IsFullscreen()})
		})
	}
	window.OnWindowEvent(events.Common.WindowFullscreen, publishFullscreen)
	window.OnWindowEvent(events.Common.WindowUnFullscreen, publishFullscreen)
}
