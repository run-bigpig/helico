package windows

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type gtkMenuFunctions struct {
	windowChild func(uintptr) uintptr
	firstChild  func(uintptr) uintptr
	widgetType  func(uintptr) string
	setVisible  func(uintptr, int32)
}

var gtkMenuAPI = sync.OnceValue(func() gtkMenuFunctions {
	// Wails puts its native menu bar first in the window's content box. Keep
	// the widget attached so GTK retains its accelerators while it is hidden.
	var api gtkMenuFunctions
	if windowChild, err := purego.Dlsym(purego.RTLD_DEFAULT, "gtk_window_get_child"); err == nil {
		purego.RegisterFunc(&api.windowChild, windowChild)
		purego.RegisterLibFunc(&api.firstChild, purego.RTLD_DEFAULT, "gtk_widget_get_first_child")
	} else {
		var children func(uintptr) uintptr
		var first func(uintptr, uint32) uintptr
		var free func(uintptr)
		purego.RegisterLibFunc(&api.windowChild, purego.RTLD_DEFAULT, "gtk_bin_get_child")
		purego.RegisterLibFunc(&children, purego.RTLD_DEFAULT, "gtk_container_get_children")
		purego.RegisterLibFunc(&first, purego.RTLD_DEFAULT, "g_list_nth_data")
		purego.RegisterLibFunc(&free, purego.RTLD_DEFAULT, "g_list_free")
		api.firstChild = func(box uintptr) uintptr {
			list := children(box)
			defer free(list)
			return first(list, 0)
		}
	}
	purego.RegisterLibFunc(&api.widgetType, purego.RTLD_DEFAULT, "g_type_name_from_instance")
	purego.RegisterLibFunc(&api.setVisible, purego.RTLD_DEFAULT, "gtk_widget_set_visible")
	return api
})

func showNativeMenu(window *application.WebviewWindow, visible bool) {
	native := uintptr(window.NativeWindow())
	if native == 0 {
		return
	}
	api := gtkMenuAPI()
	box := api.windowChild(native)
	if box == 0 || api.widgetType(box) != "GtkBox" {
		return
	}
	bar := api.firstChild(box)
	if bar == 0 {
		return
	}
	switch api.widgetType(bar) {
	case "GtkPopoverMenuBar", "GtkMenuBar":
		var show int32
		if visible {
			show = 1
		}
		api.setVisible(bar, show)
	}
}
