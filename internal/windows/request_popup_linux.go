package windows

import (
	"os"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type x11Pointer struct {
	open  func(uintptr) uintptr
	close func(uintptr) int32
	root  func(uintptr) uintptr
	query func(uintptr, uintptr, *uintptr, *uintptr, *int32, *int32, *int32, *int32, *uint32) int32
}

var popupPointerAPI = sync.OnceValue(func() x11Pointer {
	lib, err := purego.Dlopen("libX11.so.6", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return x11Pointer{}
	}
	var api x11Pointer
	purego.RegisterLibFunc(&api.open, lib, "XOpenDisplay")
	purego.RegisterLibFunc(&api.close, lib, "XCloseDisplay")
	purego.RegisterLibFunc(&api.root, lib, "XDefaultRootWindow")
	purego.RegisterLibFunc(&api.query, lib, "XQueryPointer")
	return api
})

func cursorPopupScreen() *application.Screen {
	if os.Getenv("DISPLAY") == "" {
		return nil
	}
	api := popupPointerAPI()
	if api.open == nil {
		return nil
	}
	display := api.open(0)
	if display == 0 {
		return nil
	}
	defer api.close(display)
	var root, child uintptr
	var x, y, relativeX, relativeY int32
	var buttons uint32
	if api.query(display, api.root(display), &root, &child, &x, &y, &relativeX, &relativeY, &buttons) == 0 {
		return nil
	}
	return application.ScreenNearestPhysicalPoint(application.Point{X: int(x), Y: int(y)})
}

func builtinPopupScreen([]*application.Screen) *application.Screen { return nil }

func showPopupInactive(window *application.WebviewWindow) {
	// gtk_window_present requests focus on GTK4. Showing the widget just maps it.
	handle := uintptr(window.NativeWindow())
	symbol, err := purego.Dlsym(purego.RTLD_DEFAULT, "gtk_widget_set_visible")
	if err != nil || handle == 0 {
		window.Show()
		return
	}
	var setVisible func(uintptr, int32)
	purego.RegisterFunc(&setVisible, symbol)
	keepPopupFocus(handle)
	setVisible(handle, 1)
	window.SetAlwaysOnTop(true)
}

func keepPopupFocus(window uintptr) {
	if symbol, err := purego.Dlsym(purego.RTLD_DEFAULT, "gtk_window_set_focus_on_map"); err == nil {
		var focusOnMap func(uintptr, int32)
		purego.RegisterFunc(&focusOnMap, symbol)
		focusOnMap(window, 0)
		return
	}
	// GTK4 leaves activation policy to the compositor. On X11 a zero user
	// timestamp asks the window manager to map the card without focusing it.
	var api struct {
		realize     func(uintptr)
		surface     func(uintptr) uintptr
		surfaceType func() uintptr
		isType      func(uintptr, uintptr) int32
		userTime    func(uintptr, uint32)
	}
	for _, symbol := range []struct {
		name string
		fn   any
	}{
		{"gtk_widget_realize", &api.realize},
		{"gtk_native_get_surface", &api.surface},
		{"gdk_x11_surface_get_type", &api.surfaceType},
		{"g_type_check_instance_is_a", &api.isType},
		{"gdk_x11_surface_set_user_time", &api.userTime},
	} {
		address, err := purego.Dlsym(purego.RTLD_DEFAULT, symbol.name)
		if err != nil {
			return
		}
		purego.RegisterFunc(symbol.fn, address)
	}
	api.realize(window)
	if surface := api.surface(window); surface != 0 && api.isType(surface, api.surfaceType()) != 0 {
		api.userTime(surface, 0)
	}
}
