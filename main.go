package main

import (
	"context"
	"embed"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"helico/internal/backend"
	"helico/internal/browser"
	"helico/internal/content"
	"helico/internal/desktop"
	"helico/internal/protocol"
	"helico/internal/system"
	"helico/internal/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/linux/helico.png
var applicationIcon []byte

func main() {
	setAppIdentity()
	frontend, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		log.Fatal(err)
	}
	home, err := backend.Home()
	if err != nil {
		log.Fatal(err)
	}
	core := backend.NewDesktopBackend(home, slices.Contains(os.Args[1:], "--activate-installed-update"))
	downloads := system.DownloadsDirectory()
	if acceptanceBuild {
		downloads = filepath.Join(home, "downloads")
	}
	if downloads == "" {
		downloads = filepath.Join(home, "downloads")
	}
	proxy, err := core.BrowserProxy()
	if err == nil {
		err = backend.CheckDataOwner(context.Background(), home)
	}
	var browserHost *browser.Host
	if err == nil {
		browserHost, err = browser.StartHost(context.Background(), home, "", browser.HostOptions{
			EndpointFile: core.BrowserHostFile(), Proxy: proxy,
			Downloads: browser.DownloadOptions{Directory: filepath.Join(downloads, "helico"), Open: system.OpenLocalFile,
				Reveal: system.RevealLocalFile, Mirror: core.MirrorBrowserDownload},
		})
	}
	if err != nil {
		log.Printf("Browser host: %v", err)
	} else {
		core.AttachBrowserHost(browserHost.Endpoint())
	}
	bridge := desktop.NewBridge(core)
	panels, stopPanels := windows.NewPanels()
	titleBar := &windows.TitleBar{}
	appMenu := &windows.AppMenu{}
	theme := &windows.Theme{}
	notices, revealMain := system.NewNotices()
	requestPopup := windows.NewRequestPopup(revealMain)
	desktopPet := windows.NewDesktopPet(home, revealMain)
	pluginPages, stopPluginPages, err := content.NewPluginPages(core)
	if err != nil {
		log.Fatal(err)
	}
	files := system.NewFiles(core)
	shutdown := sync.OnceFunc(func() {
		if browserHost != nil {
			browserHost.Close()
		}
		stopPluginPages()
		stopPanels()
		core.Close()
	})
	appName := protocol.DesktopName
	if runtime.GOOS == "windows" {
		// Wails uses the application name as its Windows notification sender ID.
		appName = protocol.DesktopID
	}
	app := application.New(application.Options{
		Name:        appName,
		Description: protocol.DesktopName,
		Icon:        applicationIcon,
		Assets:      application.AssetOptions{Handler: application.AssetFileServerFS(frontend), Middleware: content.ProtectAppAssets(pluginPages)},
		Services: []application.Service{
			application.NewService(bridge), application.NewService(panels), application.NewService(titleBar),
			application.NewService(appMenu), application.NewService(theme),
			application.NewService(files), application.NewService(&system.QR{}),
			application.NewService(desktop.NewUpdates(home)),
			application.NewService(notices), application.NewService(requestPopup), application.NewService(desktopPet),
			application.NewService(pluginPages),
			application.NewService(desktop.NewBrowserView(browserHost)),
		},
		OnShutdown: shutdown,
		Windows: application.WindowsOptions{
			WebviewUserDataPath:   filepath.Join(home, "webview"),
			AdditionalBrowserArgs: acceptanceBrowserArgs(),
			WndProcInterceptor:    windows.DesktopPetWindowMessage(desktopPet),
		},
	})
	windows.BindAppMenu(app, appMenu)
	windows.BindTheme(app, theme)
	windows.BindRequestPopup(app, requestPopup)
	windows.BindDesktopPet(app, desktopPet)
	bindAcceptancePopup(app)
	app.Window.OnCreate(func(created application.Window) {
		window, ok := created.(*application.WebviewWindow)
		if !ok {
			return
		}
		content.BindPreviewWindow(pluginPages, window)
		if window.Name() != "main" {
			return
		}
		system.BindFileDrops(window, files)
		bindAcceptanceWindow(app, window)
		windows.BindMainTitleBar(window, titleBar)
	})
	createMain := func() {
		app.Window.NewWithOptions(application.WebviewWindowOptions{
			Name: "main", Title: "", URL: "/", Width: 1280, Height: 820, MinWidth: 900, MinHeight: 600,
			EnableFileDrop: true,
			Hidden:         runtime.GOOS == "windows",
			Mac:            application.MacWindow{TitleBar: application.MacTitleBarHidden},
			Windows:        application.WindowsWindow{Theme: application.Light},
		})
	}
	if runtime.GOOS == "darwin" {
		reopenMain := func(*application.ApplicationEvent) {
			application.InvokeSync(func() {
				if _, exists := app.Window.GetByName("main"); !exists && app.Context().Err() == nil {
					createMain()
				}
			})
		}
		app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, reopenMain)
		app.Event.OnApplicationEvent(events.Mac.ApplicationDidBecomeActive, reopenMain)
	}
	createMain()
	runErr := app.Run()
	// The Windows message loop can end after the last window closes without
	// invoking the application shutdown hook.
	shutdown()
	if runErr != nil {
		log.Fatal(runErr)
	}
}
