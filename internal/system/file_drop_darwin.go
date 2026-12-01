package system

import (
	"log"
	"reflect"
	"strings"
	"sync"

	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type dropPoint struct{ X, Y float64 }
type dropRect struct {
	Origin dropPoint
	Size   struct{ Width, Height float64 }
}

var (
	dropWindowID       = objc.RegisterName("windowID")
	dropDraggingPoint  = objc.RegisterName("draggingLocation")
	dropConvertPoint   = objc.RegisterName("convertPoint:fromView:")
	dropBounds         = objc.RegisterName("bounds")
	dropPasteboard     = objc.RegisterName("draggingPasteboard")
	dropOperations     = objc.RegisterName("draggingSourceOperationMask")
	dropPasteboardType objc.ID
)

const dragOperationCopy = uint(1) // NSDragOperationCopy

func bindFileURLDrops(window *application.WebviewWindow) {
	var installed bool
	window.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		application.InvokeSync(func() {
			native := objc.ID(uintptr(window.NativeWindow()))
			if installed || native == 0 {
				return
			}
			class := fileURLDropViewClass()
			if class == 0 {
				return
			}
			content := native.Send(objc.RegisterName("contentView"))
			view := objc.ID(class).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("initWithFrame:"),
				objc.Send[dropRect](content, dropBounds))
			view.Send(objc.RegisterName("setWindowID:"), window.ID())
			const resizeWithContent = uint(1<<1 | 1<<4) // NSViewWidthSizable | NSViewHeightSizable
			view.Send(objc.RegisterName("setAutoresizingMask:"), resizeWithContent)
			types := objc.ID(objc.GetClass("NSArray")).Send(objc.RegisterName("arrayWithObject:"), dropPasteboardType)
			view.Send(objc.RegisterName("registerForDraggedTypes:"), types)
			content.Send(objc.RegisterName("addSubview:"), view)
			view.Send(objc.RegisterName("release"))
			installed = true
		})
	})
}

// Wails 3.1's AppKit destination handles NSFilenamesPboardType. Add a
// destination for public.file-url and send its paths through the same Wails
// drop processing. AppKit sends each drag to one registered destination.
var fileURLDropViewClass = sync.OnceValue(func() objc.Class {
	dropPasteboardType = objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("alloc")).
		Send(objc.RegisterName("initWithUTF8String:"), "public.file-url")
	windowFor := func(view objc.ID) *application.WebviewWindow {
		window, _ := application.Get().Window.GetByID(objc.Send[uint](view, dropWindowID))
		webview, _ := window.(*application.WebviewWindow)
		return webview
	}
	location := func(view, sender objc.ID) (int, int) {
		point := objc.Send[dropPoint](sender, dropDraggingPoint)
		point = objc.Send[dropPoint](view, dropConvertPoint, point, objc.ID(0))
		bounds := objc.Send[dropRect](view, dropBounds)
		return int(point.X), int(bounds.Size.Height - point.Y)
	}
	methods := []objc.MethodDef{
		// Drag delivery uses the registered types and view geometry. Keep
		// pointer events available to the webview beneath the drop destination.
		{Cmd: objc.RegisterName("hitTest:"), Fn: func(objc.ID, objc.SEL, dropPoint) objc.ID { return 0 }},
		{Cmd: objc.RegisterName("draggingEntered:"), Fn: func(view objc.ID, _ objc.SEL, sender objc.ID) uint {
			window := windowFor(view)
			if window == nil || objc.Send[uint](sender, dropOperations)&dragOperationCopy == 0 {
				return 0
			}
			window.HandleDragEnter()
			window.HandleDragOver(location(view, sender))
			return dragOperationCopy
		}},
		{Cmd: objc.RegisterName("draggingUpdated:"), Fn: func(view objc.ID, _ objc.SEL, sender objc.ID) uint {
			window := windowFor(view)
			if window == nil || objc.Send[uint](sender, dropOperations)&dragOperationCopy == 0 {
				return 0
			}
			window.HandleDragOver(location(view, sender))
			return dragOperationCopy
		}},
		{Cmd: objc.RegisterName("draggingExited:"), Fn: func(view objc.ID, _ objc.SEL, _ objc.ID) {
			if window := windowFor(view); window != nil {
				window.HandleDragLeave()
			}
		}},
		{Cmd: objc.RegisterName("prepareForDragOperation:"), Fn: func(objc.ID, objc.SEL, objc.ID) bool { return true }},
		{Cmd: objc.RegisterName("performDragOperation:"), Fn: func(view objc.ID, _ objc.SEL, sender objc.ID) bool {
			window := windowFor(view)
			if window == nil {
				return false
			}
			window.HandleDragLeave()
			paths := droppedFileURLPaths(sender.Send(dropPasteboard))
			if len(paths) == 0 {
				return false
			}
			x, y := location(view, sender)
			window.InitiateFrontendDropProcessing(paths, x, y)
			return true
		}},
	}
	class, err := objc.RegisterClass("HelicoFileURLDropView", objc.GetClass("NSView"), nil,
		[]objc.FieldDef{{Name: "windowID", Type: reflect.TypeFor[uint](), Attribute: objc.ReadWrite}}, methods)
	if err != nil {
		log.Printf("Register macOS file URL drop destination: %v", err)
	}
	return class
})

func droppedFileURLPaths(pasteboard objc.ID) []string {
	items := pasteboard.Send(objc.RegisterName("pasteboardItems"))
	count := objc.Send[uint](items, objc.RegisterName("count"))
	itemAt := objc.RegisterName("objectAtIndex:")
	stringForType := objc.RegisterName("stringForType:")
	urlClass := objc.ID(objc.GetClass("NSURL"))
	urlFromString := objc.RegisterName("URLWithString:")
	isFileURL := objc.RegisterName("isFileURL")
	urlHost := objc.RegisterName("host")
	urlPath := objc.RegisterName("path")
	utf8 := objc.RegisterName("UTF8String")
	paths := make([]string, 0, count)
	for i := range count {
		value := items.Send(itemAt, i).Send(stringForType, dropPasteboardType)
		if value == 0 {
			continue
		}
		url := urlClass.Send(urlFromString, value)
		if !objc.Send[bool](url, isFileURL) {
			continue
		}
		host := objc.Send[string](url.Send(urlHost), utf8)
		if host != "" && !strings.EqualFold(host, "localhost") {
			continue
		}
		if path := objc.Send[string](url.Send(urlPath), utf8); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}
