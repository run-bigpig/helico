package windows

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/combridge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

type nativeTheme struct {
	profileHost   w32.HWND
	applied       uintptr
	startupWindow *application.WebviewWindow
}

// WebView2 SDK COM slots, including the inherited IUnknown methods.
const (
	environmentCreateController = 3   // ICoreWebView2Environment::CreateCoreWebView2Controller
	controllerClose             = 24  // ICoreWebView2Controller::Close
	controllerGetWebView        = 25  // ICoreWebView2Controller::get_CoreWebView2
	webviewGetProfile           = 105 // ICoreWebView2_13::get_Profile
	profilePutColorScheme       = 9   // ICoreWebView2Profile::put_PreferredColorScheme
)

func webviewMethod(object *combridge.IUnknownImpl, slot int) uintptr {
	table := *(*unsafe.Pointer)(unsafe.Pointer(object))
	return *(*uintptr)(unsafe.Add(table, uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

func BindTheme(app *application.App, theme *Theme) {
	theme.current = "system"
	// App windows start with an explicit Wails theme so only this service
	// applies the Windows theme. Wails' system-theme handler would overwrite it.
	app.Event.OnApplicationEvent(events.Windows.SystemThemeChanged, func(*application.ApplicationEvent) {
		application.InvokeSync(func() {
			theme.applyChrome()
			if theme.current == "system" {
				if err := theme.updateProfile(); err != nil {
					log.Printf("Follow Windows system colour scheme in WebView2: %v", err)
				}
			}
		})
	})
	app.Window.OnCreate(func(window application.Window) {
		webview, ok := window.(*application.WebviewWindow)
		if ok {
			if webview.Name() == "main" {
				theme.startupWindow = webview
			}
			webview.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
				application.InvokeSync(func() { theme.applyWindowChrome(webview) })
			})
		}
	})
	app.Event.OnApplicationEvent(events.Windows.ApplicationStarted, func(*application.ApplicationEvent) {
		// Reveal the main window even if the renderer cannot send its saved appearance.
		time.AfterFunc(5*time.Second, func() {
			if app.Context().Err() == nil {
				application.InvokeAsync(theme.showStartupWindow)
			}
		})
	})
	app.OnShutdown(theme.closeProfileHost)
}

func (t *Theme) setNativeTheme(theme string) error {
	if t.current != theme {
		t.current = theme
		t.applyChrome()
	}
	t.showStartupWindow()
	return t.updateProfile()
}

func (t *Theme) showStartupWindow() {
	window := t.startupWindow
	if window == nil || window.NativeWindow() == nil {
		return
	}
	t.startupWindow = nil
	// Apply the saved appearance before DWM paints the window for the first time.
	t.applyWindowChrome(window)
	window.Show()
}

func (t *Theme) updateProfile() error {
	app := application.Get()
	if app.Context().Err() != nil || t.applied == t.profileScheme() || t.profileHost != 0 {
		return nil
	}
	return t.loadProfile(app.Config().Windows)
}

func (t *Theme) applyChrome() {
	for _, window := range application.Get().Window.GetAll() {
		t.applyWindowChrome(window)
	}
}

func (t *Theme) applyWindowChrome(window application.Window) {
	if hwnd := uintptr(window.NativeWindow()); hwnd != 0 && !w32.IsCurrentlyHighContrastMode() {
		w32.SetTheme(hwnd, t.isDark())
	}
}

func (t *Theme) isDark() bool {
	return t.current == "dark" || (t.current == "system" && w32.IsCurrentlyDarkMode())
}

func (t *Theme) profileScheme() uintptr {
	// Drive the system setting from SystemThemeChanged. Switching this
	// profile back to AUTO can leave existing WebViews in the forced scheme.
	if t.isDark() {
		return 2 // COREWEBVIEW2_PREFERRED_COLOR_SCHEME_DARK
	}
	return 1 // COREWEBVIEW2_PREFERRED_COLOR_SCHEME_LIGHT
}

func (t *Theme) applyProfile(profile *combridge.IUnknownImpl) error {
	scheme := t.profileScheme()
	result, _, _ := syscall.SyscallN(webviewMethod(profile, profilePutColorScheme), uintptr(unsafe.Pointer(profile)), scheme)
	if result != 0 {
		return syscall.Errno(result)
	}
	t.applied = scheme
	return nil
}

func (t *Theme) loadProfile(options application.WindowsOptions) error {
	// A hidden blank controller opens the same default profile as the Wails
	// windows. WebView2 propagates the profile's colour scheme to all its views.
	t.profileHost = w32.CreateWindowEx(0, windows.StringToUTF16Ptr("STATIC"), nil, w32.WS_POPUP,
		0, 0, 0, 0, 0, 0, w32.GetModuleHandle(""), nil)
	if t.profileHost == 0 {
		return errors.New("create WebView2 theme host window")
	}
	// Options must match Wails' shared WebView2 environment.
	disabled := append([]string{"msSmartScreenProtection"}, options.DisabledFeatures...)
	args := []string{"--disable-features=" + strings.Join(uniqueFeatures(disabled), ",")}
	if len(options.EnabledFeatures) > 0 {
		args = append(args, "--enable-features="+strings.Join(uniqueFeatures(options.EnabledFeatures), ","))
	}
	args = append(args, options.AdditionalBrowserArgs...)
	err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(profileEnvironment{t},
		webviewloader.WithBrowserExecutableFolder(options.WebviewBrowserPath),
		webviewloader.WithUserDataFolder(options.WebviewUserDataPath),
		webviewloader.WithAdditionalBrowserArguments(strings.Join(args, " ")))
	if err != nil {
		t.closeProfileHost()
		return fmt.Errorf("open shared WebView2 theme environment: %w", err)
	}
	return nil
}

func uniqueFeatures(features []string) []string {
	unique := make([]string, 0, len(features))
	for _, feature := range features {
		if !slices.Contains(unique, feature) {
			unique = append(unique, feature)
		}
	}
	return unique
}

func (t *Theme) closeProfileHost() {
	if t.profileHost != 0 {
		w32.DestroyWindow(t.profileHost)
		t.profileHost = 0
	}
}

type profileEnvironment struct{ theme *Theme }

func (h profileEnvironment) EnvironmentCompleted(code webviewloader.HRESULT, environment *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	t := h.theme
	if t.profileHost == 0 {
		return 0
	}
	if code != 0 || environment == nil {
		t.closeProfileHost()
		log.Printf("Open shared WebView2 theme environment: HRESULT 0x%08x", uint32(code))
		return 0
	}
	controllerHandler := combridge.New[themeControllerCompleted](t)
	defer controllerHandler.Close()
	// The COM method takes an HWND by value.
	result, _, _ := syscall.SyscallN(webviewMethod(environment, environmentCreateController),
		uintptr(unsafe.Pointer(environment)), uintptr(t.profileHost), controllerHandler.Ref())
	if result != 0 {
		t.closeProfileHost()
		log.Printf("Create WebView2 theme controller: %v", syscall.Errno(result))
	}
	return 0
}

type themeControllerCompleted interface {
	controllerCompleted(webviewloader.HRESULT, *combridge.IUnknownImpl)
}

func init() {
	combridge.RegisterVTable[combridge.IUnknown, themeControllerCompleted](
		"{6c4819f3-c9b7-4260-8127-c9f5bde7f68c}",
		func(this uintptr, code webviewloader.HRESULT, controller *combridge.IUnknownImpl) uintptr {
			combridge.Resolve[themeControllerCompleted](this).controllerCompleted(code, controller)
			return 0
		})
}

func (t *Theme) controllerCompleted(code webviewloader.HRESULT, controller *combridge.IUnknownImpl) {
	defer t.closeProfileHost()
	if code != 0 || controller == nil {
		log.Printf("Create WebView2 theme controller: HRESULT 0x%08x", uint32(code))
		return
	}
	defer syscall.SyscallN(webviewMethod(controller, controllerClose), uintptr(unsafe.Pointer(controller)))
	if t.profileHost == 0 {
		return
	}
	var webview *combridge.IUnknownImpl
	result, _, _ := syscall.SyscallN(webviewMethod(controller, controllerGetWebView),
		uintptr(unsafe.Pointer(controller)), uintptr(unsafe.Pointer(&webview)))
	if result != 0 || webview == nil {
		log.Printf("Get theme WebView2: HRESULT 0x%08x", uint32(result))
		return
	}
	defer webview.Release()
	iid := windows.GUID{Data1: 0xf75f09a8, Data2: 0x667e, Data3: 0x4983, Data4: [8]byte{0x88, 0xd6, 0xc8, 0x77, 0x3f, 0x31, 0x5e, 0x84}}
	var withProfile *combridge.IUnknownImpl
	if err := webview.QueryInterface(&iid, &withProfile); err != nil {
		log.Printf("Get WebView2 profile interface: %v", err)
		return
	}
	defer withProfile.Release()
	var profile *combridge.IUnknownImpl
	result, _, _ = syscall.SyscallN(webviewMethod(withProfile, webviewGetProfile),
		uintptr(unsafe.Pointer(withProfile)), uintptr(unsafe.Pointer(&profile)))
	if result != 0 || profile == nil {
		log.Printf("Get WebView2 theme profile: HRESULT 0x%08x", uint32(result))
		return
	}
	// WebView2 invalidates this interface when its controller closes.
	defer profile.Release()
	if err := t.applyProfile(profile); err != nil {
		log.Printf("Set the shared WebView2 colour scheme: %v", err)
	}
}
