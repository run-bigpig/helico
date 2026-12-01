package windows

import (
	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type nativeTheme struct{}

func (t *Theme) setNativeTheme(theme string) error {
	if theme == t.current {
		return nil
	}
	var appearance objc.ID
	if theme != "system" {
		name := "NSAppearanceNameAqua"
		if theme == "dark" {
			name = "NSAppearanceNameDarkAqua"
		}
		nsName := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), name)
		appearance = objc.ID(objc.GetClass("NSAppearance")).Send(objc.RegisterName("appearanceNamed:"), nsName)
	}
	app := objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
	app.Send(objc.RegisterName("setAppearance:"), appearance)
	t.current = theme
	return nil
}

func BindTheme(*application.App, *Theme) {}
