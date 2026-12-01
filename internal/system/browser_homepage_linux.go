package system

import (
	"sync"

	"github.com/ebitengine/purego"
)

type browserGIO struct {
	defaultForScheme func(string) uintptr
	id, name         func(uintptr) string
	unref            func(uintptr)
}

var loadBrowserGIO = sync.OnceValue(func() *browserGIO {
	library, err := purego.Dlopen("libgio-2.0.so.0", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil
	}
	api := &browserGIO{}
	purego.RegisterLibFunc(&api.defaultForScheme, library, "g_app_info_get_default_for_uri_scheme")
	purego.RegisterLibFunc(&api.id, library, "g_app_info_get_id")
	purego.RegisterLibFunc(&api.name, library, "g_app_info_get_name")
	purego.RegisterLibFunc(&api.unref, library, "g_object_unref")
	return api
})

func defaultBrowserID() string {
	api := loadBrowserGIO()
	if api == nil {
		return ""
	}
	app := api.defaultForScheme("https")
	if app == 0 {
		return ""
	}
	defer api.unref(app)
	if browser := browserApplicationID(api.id(app)); browser != "" {
		return browser
	}
	return browserApplicationID(api.name(app))
}
