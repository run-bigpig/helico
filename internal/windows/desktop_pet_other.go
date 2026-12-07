//go:build !windows

package windows

import (
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func newDesktopPetWindow(options application.WebviewWindowOptions) *application.WebviewWindow {
	return application.Get().Window.NewWithOptions(options)
}

func prepareDesktopPetWindow(*application.WebviewWindow) bool { return false }

func showDesktopPetWindow(window *application.WebviewWindow)     { window.Show() }
func desktopPetPointer() (application.Point, bool, bool)         { return application.Point{}, false, false }
func desktopPetNativeSize(*application.WebviewWindow) (int, int) { return 0, 0 }
func setDesktopPetMask(*application.WebviewWindow, int, int, application.Rect, int, PetBubbleLayout, []PetHitRun) bool {
	return false
}

func DesktopPetWindowMessage(*DesktopPet) func(uintptr, uint32, uintptr, uintptr) (uintptr, bool) {
	return nil
}

func desktopPetDoubleClick(time.Duration, application.Point, application.Point) bool { return false }
