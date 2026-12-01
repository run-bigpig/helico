package system

import (
	"encoding/base64"
	"unsafe"

	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func openWithIcon(path string) *string {
	return application.InvokeSyncWithResult(func() *string {
		workspace := objc.ID(objc.GetClass("NSWorkspace")).Send(objc.RegisterName("sharedWorkspace"))
		name := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), path)
		image := workspace.Send(objc.RegisterName("iconForFile:"), name)
		rect := [4]float64{0, 0, 64, 64} // NSRect in points.
		cg := image.Send(objc.RegisterName("CGImageForProposedRect:context:hints:"), &rect, objc.ID(0), objc.ID(0))
		if cg == 0 {
			return nil
		}
		bitmap := objc.ID(objc.GetClass("NSBitmapImageRep")).Send(objc.RegisterName("alloc")).
			Send(objc.RegisterName("initWithCGImage:"), cg)
		defer bitmap.Send(objc.RegisterName("release"))
		properties := objc.ID(objc.GetClass("NSDictionary")).Send(objc.RegisterName("dictionary"))
		const pngFileType = 4 // NSBitmapImageFileTypePNG
		data := bitmap.Send(objc.RegisterName("representationUsingType:properties:"), uint(pngFileType), properties)
		size := objc.Send[uint](data, objc.RegisterName("length"))
		bytes := objc.Send[*byte](data, objc.RegisterName("bytes"))
		if bytes == nil || size == 0 {
			return nil
		}
		icon := "data:image/png;base64," + base64.StdEncoding.EncodeToString(unsafe.Slice(bytes, size))
		return &icon
	})
}
