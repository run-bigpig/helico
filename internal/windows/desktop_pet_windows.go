package windows

import (
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

var (
	petWTS               = windows.NewLazySystemDLL("wtsapi32.dll")
	petRegisterSession   = petWTS.NewProc("WTSRegisterSessionNotification")
	petUnregisterSession = petWTS.NewProc("WTSUnRegisterSessionNotification")
	petUser32            = windows.NewLazySystemDLL("user32.dll")
	petGDI32             = windows.NewLazySystemDLL("gdi32.dll")
	petSetWindowRgn      = petUser32.NewProc("SetWindowRgn")
	petDoubleClickTime   = petUser32.NewProc("GetDoubleClickTime")
	petCreateRectRegion  = petGDI32.NewProc("CreateRectRgn")
	petCreateRoundRegion = petGDI32.NewProc("CreateRoundRectRgn")
	petCreatePolyRegion  = petGDI32.NewProc("CreatePolygonRgn")
	petExtCreateRegion   = petGDI32.NewProc("ExtCreateRegion")
	petCombineRegion     = petGDI32.NewProc("CombineRgn")
	petDeleteObject      = petGDI32.NewProc("DeleteObject")
)

func newDesktopPetWindow(options application.WebviewWindowOptions) *application.WebviewWindow {
	window := newInactiveFramelessWindow(options)
	handle := w32.HWND(uintptr(window.NativeWindow()))
	style := w32.GetWindowLongPtr(handle, w32.GWL_EXSTYLE)
	w32.SetWindowLongPtr(handle, w32.GWL_EXSTYLE, style|w32.WS_EX_NOACTIVATE)
	if registered, _, _ := petRegisterSession.Call(uintptr(handle), 0); registered != 0 {
		window.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) {
			petUnregisterSession.Call(uintptr(handle))
		})
	}
	return window
}

// DesktopPetWindowMessage keeps mouse input from activating the composition host
// and receives lock notifications for its Windows session.
func DesktopPetWindowMessage(p *DesktopPet) func(uintptr, uint32, uintptr, uintptr) (uintptr, bool) {
	const (
		sessionChange = 0x02B1 // WM_WTSSESSION_CHANGE
		sessionLock   = 7
		sessionUnlock = 8
		noActivate    = 3 // MA_NOACTIVATE
	)
	return func(hwnd uintptr, message uint32, event, coordinates uintptr) (uintptr, bool) {
		switch message {
		case w32.WM_MOUSEACTIVATE, w32.WM_LBUTTONDOWN, w32.WM_LBUTTONUP, sessionChange:
		default:
			return 0, false
		}
		if p.window == nil || hwnd != uintptr(p.window.NativeWindow()) {
			return 0, false
		}
		switch message {
		case w32.WM_MOUSEACTIVATE:
			return noActivate, true
		case w32.WM_LBUTTONDOWN:
			// Keep primary input on the host so a click cannot move WebView2
			// keyboard focus off the application under the pet.
			width, height := desktopPetNativeSize(p.window)
			if width > 0 && height > 0 {
				p.grab(int(w32.GET_X_LPARAM(coordinates))*p.windowBounds.Width/width,
					int(w32.GET_Y_LPARAM(coordinates))*p.windowBounds.Height/height)
			}
			return 0, true
		case w32.WM_LBUTTONUP:
			return 0, true
		case sessionChange:
			if event == sessionLock || event == sessionUnlock {
				p.suspend(p.sleeping, event == sessionLock)
			}
		}
		return 0, false
	}
}

// WebView2 can defer renderer startup while hidden. An empty native region lets
// it initialise without either an empty window or a hit target appearing.
func prepareDesktopPetWindow(window *application.WebviewWindow) bool {
	region, _, _ := petCreateRectRegion.Call(0, 0, 0, 0)
	return setDesktopPetRegion(window, region)
}

func showDesktopPetWindow(window *application.WebviewWindow) {
	w32.ShowWindow(w32.HWND(uintptr(window.NativeWindow())), w32.SW_SHOWNOACTIVATE)
	window.Show()
}

func desktopPetPointer() (application.Point, bool, bool) {
	x, y, ok := w32.GetCursorPos()
	button := w32.VK_LBUTTON
	if w32.GetSystemMetrics(w32.SM_SWAPBUTTON) != 0 {
		button = w32.VK_RBUTTON
	}
	return application.Point{X: x, Y: y}, ok && w32.GetAsyncKeyState(button)&0x8000 != 0, ok
}

func desktopPetDoubleClick(elapsed time.Duration, last, current application.Point) bool {
	interval, _, _ := petDoubleClickTime.Call()
	return elapsed <= time.Duration(interval)*time.Millisecond &&
		petAbs(current.X-last.X) <= w32.GetSystemMetrics(w32.SM_CXDOUBLECLK)/2 &&
		petAbs(current.Y-last.Y) <= w32.GetSystemMetrics(w32.SM_CYDOUBLECLK)/2
}

func desktopPetNativeSize(window *application.WebviewWindow) (int, int) {
	rect := w32.GetClientRect(w32.HWND(uintptr(window.NativeWindow())))
	if rect == nil {
		return 0, 0
	}
	return int(rect.Right - rect.Left), int(rect.Bottom - rect.Top)
}

// A window region makes empty pixels pass through to other applications immediately,
// including when the mouse enters and clicks between two compositor frames.
func setDesktopPetMask(window *application.WebviewWindow, width, height int, bounds application.Rect, size int, bubble PetBubbleLayout, runs []PetHitRun) bool {
	if width <= 0 || height <= 0 || bounds.Width <= 0 || bounds.Height <= 0 || len(runs) == 0 {
		return false
	}
	const headerBytes = 32
	const rectangleBytes = 16
	const regionRectangles = 1
	scaleX := func(x int) int32 { return int32(x * width / bounds.Width) }
	scaleY := func(y int) int32 { return int32(y * height / bounds.Height) }
	spriteX := scaleX(bubble.SpriteX)
	spriteY := scaleY(bubble.SpriteY)
	data := []int32{headerBytes, regionRectangles, int32(len(runs)), int32(len(runs) * rectangleBytes),
		spriteX, spriteY, scaleX(bubble.SpriteX + size), scaleY(bubble.SpriteY + size)}
	for _, run := range runs {
		data = append(data,
			spriteX+scaleX(run.From*size)/petMaskSize, spriteY+scaleY(run.Y*size)/petMaskSize,
			spriteX+scaleX(run.To*size)/petMaskSize, spriteY+scaleY((run.Y+1)*size)/petMaskSize)
	}
	region, _, _ := petExtCreateRegion.Call(0, uintptr(len(data)*4), uintptr(unsafe.Pointer(&data[0])))
	if region == 0 {
		return false
	}
	if bubble.Width > 0 {
		const union = 2 // RGN_OR
		body, _, _ := petCreateRoundRegion.Call(uintptr(scaleX(bubble.X)), uintptr(scaleY(bubble.Y)),
			uintptr(scaleX(bubble.X+bubble.Width)), uintptr(scaleY(bubble.Y+bubble.Height)), uintptr(scaleX(24)), uintptr(scaleY(24)))
		baseY, tipY := bubble.Y+bubble.Height-1, bubble.Y+bubble.Height+petBubbleTail
		if bubble.Below {
			baseY, tipY = bubble.Y+1, bubble.Y-petBubbleTail
		}
		x := bubble.X + bubble.TailX
		tail := [...]int32{scaleX(x - 8), scaleY(baseY), scaleX(x + 8), scaleY(baseY), scaleX(x), scaleY(tipY)}
		tailRegion, _, _ := petCreatePolyRegion.Call(uintptr(unsafe.Pointer(&tail[0])), 3, 1)
		bodyResult, _, _ := petCombineRegion.Call(region, region, body, union)
		tailResult, _, _ := petCombineRegion.Call(region, region, tailRegion, union)
		petDeleteObject.Call(body)
		petDeleteObject.Call(tailRegion)
		if bodyResult == 0 || tailResult == 0 {
			petDeleteObject.Call(region)
			return false
		}
	}
	return setDesktopPetRegion(window, region)
}

func setDesktopPetRegion(window *application.WebviewWindow, region uintptr) bool {
	if region == 0 {
		return false
	}
	handle := uintptr(window.NativeWindow())
	result, _, _ := petSetWindowRgn.Call(handle, region, 1)
	if result == 0 {
		petDeleteObject.Call(region)
	}
	return result != 0
}
