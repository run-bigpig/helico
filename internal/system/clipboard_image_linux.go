//go:build !gtk3

package system

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/wailsapp/wails/v3/pkg/application"

	"helico/internal/attachments"
)

type gtkImageClipboard struct {
	displayDefault   func() uintptr
	displayClipboard func(uintptr) uintptr
	formats          func(uintptr) uintptr
	containsMIME     func(uintptr, string) int32
	readClipboard    func(uintptr, **byte, int32, uintptr, uintptr, uintptr)
	finishClipboard  func(uintptr, uintptr, uintptr, uintptr) uintptr
	readStream       func(uintptr, unsafe.Pointer, uintptr, int32, uintptr, uintptr, uintptr)
	finishStream     func(uintptr, uintptr, *uintptr, uintptr) int32
	alloc            func(uintptr) unsafe.Pointer
	free             func(unsafe.Pointer)
	objectUnref      func(uintptr)
	newCancellable   func() uintptr
	cancel           func(uintptr)
	newBytes         func(*byte, uintptr) uintptr
	bytesUnref       func(uintptr)
	newProvider      func(string, uintptr) uintptr
	setContent       func(uintptr, uintptr) int32
}

var loadGTKImageClipboard = sync.OnceValue(func() *gtkImageClipboard {
	library, err := purego.Dlopen("libgtk-4.so.1", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil
	}
	clipboard := &gtkImageClipboard{}
	purego.RegisterLibFunc(&clipboard.displayDefault, library, "gdk_display_get_default")
	purego.RegisterLibFunc(&clipboard.displayClipboard, library, "gdk_display_get_clipboard")
	purego.RegisterLibFunc(&clipboard.formats, library, "gdk_clipboard_get_formats")
	purego.RegisterLibFunc(&clipboard.containsMIME, library, "gdk_content_formats_contain_mime_type")
	purego.RegisterLibFunc(&clipboard.readClipboard, library, "gdk_clipboard_read_async")
	purego.RegisterLibFunc(&clipboard.finishClipboard, library, "gdk_clipboard_read_finish")
	purego.RegisterLibFunc(&clipboard.readStream, library, "g_input_stream_read_all_async")
	purego.RegisterLibFunc(&clipboard.finishStream, library, "g_input_stream_read_all_finish")
	purego.RegisterLibFunc(&clipboard.alloc, library, "g_malloc")
	purego.RegisterLibFunc(&clipboard.free, library, "g_free")
	purego.RegisterLibFunc(&clipboard.objectUnref, library, "g_object_unref")
	purego.RegisterLibFunc(&clipboard.newCancellable, library, "g_cancellable_new")
	purego.RegisterLibFunc(&clipboard.cancel, library, "g_cancellable_cancel")
	purego.RegisterLibFunc(&clipboard.newBytes, library, "g_bytes_new")
	purego.RegisterLibFunc(&clipboard.bytesUnref, library, "g_bytes_unref")
	purego.RegisterLibFunc(&clipboard.newProvider, library, "gdk_content_provider_new_for_bytes")
	purego.RegisterLibFunc(&clipboard.setContent, library, "gdk_clipboard_set_content")
	return clipboard
})

type clipboardImageResult struct {
	png []byte
	err error
}

type clipboardImageRead struct {
	result      chan clipboardImageResult
	cancellable uintptr
	buffer      unsafe.Pointer
}

// These requests and the callback run on GTK's main thread.
var gtkClipboardImageReads = make(map[uintptr]clipboardImageRead)
var nextClipboardImageRead uintptr

var gtkClipboardStreamReady = purego.NewCallback(func(source, response, id uintptr) {
	read := gtkClipboardImageReads[id]
	delete(gtkClipboardImageReads, id)
	gtk := loadGTKImageClipboard()
	defer gtk.objectUnref(read.cancellable)
	defer gtk.free(read.buffer)
	var size uintptr
	if gtk.finishStream(source, response, &size, 0) == 0 {
		read.result <- clipboardImageResult{err: fmt.Errorf("could not read clipboard PNG")}
		return
	}
	if size > attachments.MaxBytes {
		read.result <- clipboardImageResult{err: fmt.Errorf("clipboard image exceeds %d bytes", attachments.MaxBytes)}
		return
	}
	read.result <- clipboardImageResult{png: bytes.Clone(unsafe.Slice((*byte)(read.buffer), size))}
})

var gtkClipboardImageReady = purego.NewCallback(func(source, response, id uintptr) {
	read := gtkClipboardImageReads[id]
	gtk := loadGTKImageClipboard()
	stream := gtk.finishClipboard(source, response, 0, 0)
	if stream == 0 {
		delete(gtkClipboardImageReads, id)
		gtk.objectUnref(read.cancellable)
		read.result <- clipboardImageResult{}
		return
	}
	defer gtk.objectUnref(stream)
	// Read the clipboard's PNG bytes with one extra byte to detect the size limit.
	// The native buffer stays live through the asynchronous GIO read.
	read.buffer = gtk.alloc(attachments.MaxBytes + 1)
	gtkClipboardImageReads[id] = read
	gtk.readStream(stream, read.buffer, attachments.MaxBytes+1, 0, read.cancellable, gtkClipboardStreamReady, id)
})

func readClipboardImage(ctx context.Context) (string, error) {
	gtk := loadGTKImageClipboard()
	if gtk == nil {
		return "", nil
	}
	result := make(chan clipboardImageResult, 1)
	var id uintptr
	application.InvokeAsync(func() {
		if ctx.Err() != nil {
			result <- clipboardImageResult{err: ctx.Err()}
			return
		}
		display := gtk.displayDefault()
		if display == 0 {
			result <- clipboardImageResult{}
			return
		}
		clipboard := gtk.displayClipboard(display)
		if clipboard == 0 || gtk.containsMIME(gtk.formats(clipboard), "image/png") == 0 {
			result <- clipboardImageResult{}
			return
		}
		nextClipboardImageRead++
		id = nextClipboardImageRead
		read := clipboardImageRead{result: result, cancellable: gtk.newCancellable()}
		gtkClipboardImageReads[id] = read
		mime := []byte("image/png\x00")
		formats := [2]*byte{&mime[0], nil}
		gtk.readClipboard(clipboard, &formats[0], 0, read.cancellable, gtkClipboardImageReady, id)
		runtime.KeepAlive(mime)
	})
	select {
	case read := <-result:
		return base64.StdEncoding.EncodeToString(read.png), read.err
	case <-ctx.Done():
		application.InvokeAsync(func() {
			if read, ok := gtkClipboardImageReads[id]; ok {
				gtk.cancel(read.cancellable)
			}
		})
		return "", ctx.Err()
	}
}

func writeClipboardImage(ctx context.Context, png []byte) (bool, error) {
	gtk := loadGTKImageClipboard()
	if gtk == nil {
		return false, nil
	}
	return application.InvokeSyncWithResultAndError(func() (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		display := gtk.displayDefault()
		if display == 0 {
			return false, nil
		}
		clipboard := gtk.displayClipboard(display)
		if clipboard == 0 {
			return false, nil
		}
		data := gtk.newBytes(&png[0], uintptr(len(png)))
		defer gtk.bytesUnref(data)
		provider := gtk.newProvider("image/png", data)
		defer gtk.objectUnref(provider)
		if gtk.setContent(clipboard, provider) == 0 {
			return false, fmt.Errorf("could not set clipboard PNG")
		}
		return true, nil
	})
}
