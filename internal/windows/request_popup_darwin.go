package windows

import (
	"strconv"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type cursorLocation struct{ X, Y float64 }

type popupDisplayFunctions struct {
	builtin  func(uint32) uint32
	event    func(uintptr) uintptr
	location func(uintptr) cursorLocation
	release  func(uintptr)
}

var popupDisplayAPI = sync.OnceValue(func() popupDisplayFunctions {
	var api popupDisplayFunctions
	graphics, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY)
	if err != nil {
		return api
	}
	purego.RegisterLibFunc(&api.builtin, graphics, "CGDisplayIsBuiltin")
	foundation, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY)
	if err != nil {
		return api
	}
	purego.RegisterLibFunc(&api.event, graphics, "CGEventCreate")
	purego.RegisterLibFunc(&api.location, graphics, "CGEventGetLocation")
	purego.RegisterLibFunc(&api.release, foundation, "CFRelease")
	return api
})

func builtinPopupScreen(screens []*application.Screen) *application.Screen {
	api := popupDisplayAPI()
	if api.builtin != nil {
		for _, screen := range screens {
			if id, err := strconv.ParseInt(screen.ID, 10, 32); err == nil && api.builtin(uint32(id)) != 0 {
				return screen
			}
		}
	}
	return nil
}

func popupCursorPosition() (application.Point, bool) {
	api := popupDisplayAPI()
	if api.event == nil {
		return application.Point{}, false
	}
	event := api.event(0)
	if event == 0 {
		return application.Point{}, false
	}
	defer api.release(event)
	point := api.location(event)
	return application.Point{X: int(point.X), Y: int(point.Y)}, true
}

func cursorPopupScreen() *application.Screen {
	point, ok := popupCursorPosition()
	if !ok {
		return nil
	}
	return application.ScreenNearestDipPoint(point)
}

func showPopupInactive(window *application.WebviewWindow) { window.Show() }
