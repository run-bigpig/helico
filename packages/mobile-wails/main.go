//go:build (android || ios) && cgo

package main

import (
	"embed"
	"log"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var frontend embed.FS

// Android can create a new Activity and WebView inside the existing Go process.
// Wails refreshes its Java bridge before invoking the mobile entry point again.
var started atomic.Bool

func main() {
	if !started.CompareAndSwap(false, true) {
		return
	}
	service := &RemoteService{platform: mobilePlatform{}}
	app := application.New(application.Options{
		Name:        "Helico",
		Description: "Helico Remote",
		Services:    []application.Service{application.NewService(service)},
		Assets:      application.AssetOptions{Handler: application.AssetFileServerFS(frontend)},
		IOS:         application.IOSOptions{DisableInspectable: true, DisableLinkPreview: true},
	})
	service.emit = func(name string, data any) { app.Event.Emit(name, data) }
	go receiveNativeEvents(service)
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Helico", Width: 440, Height: 850, URL: "/",
		BackgroundColour: application.NewRGB(247, 248, 251),
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
