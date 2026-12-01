package windows

import (
	"errors"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/unix"
)

type nativeTheme struct {
	themeNameOverridden bool
}

type gtkThemeFunctions struct {
	settings          func() uintptr
	set               func(uintptr, string, int32, uintptr)
	setString         func(uintptr, string, string, uintptr)
	getString         func(uintptr, string, **byte, uintptr)
	free              func(unsafe.Pointer)
	reset             func(uintptr, string)
	nativeColorScheme bool
}

var gtkThemeAPI = sync.OnceValue(func() gtkThemeFunctions {
	var api gtkThemeFunctions
	purego.RegisterLibFunc(&api.settings, purego.RTLD_DEFAULT, "gtk_settings_get_default")
	purego.RegisterLibFunc(&api.set, purego.RTLD_DEFAULT, "g_object_set")
	purego.RegisterLibFunc(&api.setString, purego.RTLD_DEFAULT, "g_object_set")
	purego.RegisterLibFunc(&api.getString, purego.RTLD_DEFAULT, "g_object_get")
	purego.RegisterLibFunc(&api.free, purego.RTLD_DEFAULT, "g_free")
	purego.RegisterLibFunc(&api.reset, purego.RTLD_DEFAULT, "gtk_settings_reset_property")
	var checkVersion func(uint32, uint32, uint32) uintptr
	purego.RegisterLibFunc(&checkVersion, purego.RTLD_DEFAULT, "gtk_check_version")
	api.nativeColorScheme = checkVersion(4, 20, 0) == 0
	return api
})

func (t *Theme) setNativeTheme(theme string) error {
	if theme == t.current {
		return nil
	}
	api := gtkThemeAPI()
	settings := api.settings()
	if settings == 0 {
		return errors.New("GTK settings unavailable")
	}
	const (
		preferDark = "gtk-application-prefer-dark-theme"
		scheme     = "gtk-interface-color-scheme"
		themeName  = "gtk-theme-name"
	)
	if t.themeNameOverridden {
		api.reset(settings, themeName)
		t.themeNameOverridden = false
	}
	if theme == "system" {
		api.reset(settings, preferDark)
		if api.nativeColorScheme {
			api.reset(settings, scheme)
		}
	} else {
		var nativeScheme int32 = 3 // GTK_INTERFACE_COLOR_SCHEME_LIGHT
		var dark int32
		if theme == "dark" {
			dark = 1
			nativeScheme = 2 // GTK_INTERFACE_COLOR_SCHEME_DARK
		} else {
			// Older WebKitGTK also infers dark mode from the GTK theme name.
			// Keep its light variant until the application follows the system again.
			var name *byte
			api.getString(settings, themeName, &name, 0)
			if name != nil {
				current := unix.BytePtrToString(name)
				api.free(unsafe.Pointer(name))
				if strings.HasSuffix(strings.ToLower(current), "-dark") {
					current = current[:len(current)-len("-dark")]
				}
				if current != "" {
					api.setString(settings, themeName, current, 0)
					t.themeNameOverridden = true
				}
			}
		}
		api.set(settings, preferDark, dark, 0)
		if api.nativeColorScheme {
			api.set(settings, scheme, nativeScheme, 0)
		}
	}
	t.current = theme
	return nil
}

func BindTheme(*application.App, *Theme) {}
