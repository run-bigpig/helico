package windows

import (
	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type titleBarPoint struct{ X, Y float64 }
type titleBarSize struct{ Width, Height float64 }
type titleBarRect struct {
	Origin titleBarPoint
	Size   titleBarSize
}

var (
	standardWindowButton = objc.RegisterName("standardWindowButton:")
	viewSuperview        = objc.RegisterName("superview")
	viewFrame            = objc.RegisterName("frame")
	viewSetFrame         = objc.RegisterName("setFrame:")
	viewSetFrameOrigin   = objc.RegisterName("setFrameOrigin:")
	windowStyleMask      = objc.RegisterName("styleMask")
)

func (t *TitleBar) setCompact(window *application.WebviewWindow, compact bool) {
	application.InvokeSync(func() {
		t.compact = compact
		t.positionButtons(window)
	})
}

func (t *TitleBar) bindNative(window *application.WebviewWindow) {
	var stopTracking func()
	apply := func(*application.WindowEvent) {
		application.InvokeSync(func() {
			if native := objc.ID(uintptr(window.NativeWindow())); stopTracking == nil && native != 0 {
				stopTracking = trackFullscreenFrame(native)
			}
			t.positionButtons(window)
		})
	}
	window.OnWindowEvent(events.Common.WindowShow, apply)
	window.OnWindowEvent(events.Common.WindowRuntimeReady, apply)
	window.OnWindowEvent(events.Common.WindowDidResize, apply)
	window.OnWindowEvent(events.Common.WindowUnFullscreen, apply)
	window.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) {
		application.InvokeSync(func() {
			if stopTracking != nil {
				stopTracking()
			}
		})
	})
}

func trackFullscreenFrame(native objc.ID) func() {
	center := objc.ID(objc.GetClass("NSNotificationCenter")).Send(objc.RegisterName("defaultCenter"))
	strings := objc.ID(objc.GetClass("NSString"))
	observe := func(name string, callback func()) objc.ID {
		notification := strings.Send(objc.RegisterName("stringWithUTF8String:"), name)
		block := objc.NewBlock(func(_ objc.Block, _ objc.ID) { callback() })
		defer block.Release()
		return center.Send(objc.RegisterName("addObserverForName:object:queue:usingBlock:"), notification, native, objc.ID(0), block)
	}
	screenArea := func() titleBarRect {
		screen := native.Send(objc.RegisterName("screen"))
		if screen == 0 {
			return titleBarRect{}
		}
		return objc.Send[titleBarRect](screen, objc.RegisterName("visibleFrame"))
	}
	var normal, available titleBarRect
	enter := observe("NSWindowWillEnterFullScreenNotification", func() {
		normal = objc.Send[titleBarRect](native, viewFrame)
		available = screenArea()
	})
	exit := observe("NSWindowDidExitFullScreenNotification", func() {
		current := objc.Send[titleBarRect](native, viewFrame)
		// On a small display AppKit can restore its earlier, oversized zoom frame.
		// Preserve the last fitting frame when the same work area is still available.
		if available.Size.Width > 0 && screenArea() == available &&
			normal.Size.Width <= available.Size.Width && normal.Size.Height <= available.Size.Height &&
			(current.Size.Width > available.Size.Width || current.Size.Height > available.Size.Height) {
			native.Send(objc.RegisterName("setFrame:display:"), normal, true)
		}
		normal, available = titleBarRect{}, titleBarRect{}
	})
	return func() {
		remove := objc.RegisterName("removeObserver:")
		center.Send(remove, enter)
		center.Send(remove, exit)
	}
}

func (t *TitleBar) positionButtons(window *application.WebviewWindow) {
	native := objc.ID(uintptr(window.NativeWindow()))
	const fullScreenMask = 1 << 14 // NSWindowStyleMaskFullScreen
	if native == 0 || objc.Send[uint](native, windowStyleMask)&fullScreenMask != 0 {
		return
	}
	// AppKit can replace the standard buttons and their container while changing
	// window modes. Resolve the current views on each layout pass.
	var buttons [3]objc.ID
	var frames [3]titleBarRect
	for index := range buttons {
		buttons[index] = objc.Send[objc.ID](native, standardWindowButton, uint(index))
		if buttons[index] == 0 {
			return
		}
		frames[index] = objc.Send[titleBarRect](buttons[index], viewFrame)
	}
	buttonView := objc.Send[objc.ID](buttons[0], viewSuperview)
	if buttonView == 0 || buttonView != objc.Send[objc.ID](buttons[1], viewSuperview) ||
		buttonView != objc.Send[objc.ID](buttons[2], viewSuperview) {
		return
	}
	container := objc.Send[objc.ID](buttonView, viewSuperview)
	if container == 0 {
		return
	}

	// Match helico's Electron offsets and keep AppKit's button spacing and order.
	x, y := 20.0, 19.0
	if t.compact {
		y = 13
	}
	windowFrame := objc.Send[titleBarRect](native, viewFrame)
	containerFrame := objc.Send[titleBarRect](container, viewFrame)
	containerFrame.Size.Height = frames[0].Size.Height + 2*y
	containerFrame.Origin.Y = windowFrame.Size.Height - containerFrame.Size.Height
	container.Send(viewSetFrame, containerFrame)

	delta := x - frames[0].Origin.X
	if frames[0].Origin.X > frames[2].Origin.X {
		delta = windowFrame.Size.Width - x - (frames[0].Origin.X + frames[0].Size.Width)
	}
	for index, button := range buttons {
		button.Send(viewSetFrameOrigin, titleBarPoint{X: frames[index].Origin.X + delta, Y: y})
	}
}
