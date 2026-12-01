package desktop

import (
	"context"
	"log"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"

	"helico/internal/backend"
	"helico/internal/protocol"
)

type Bridge struct {
	core *backend.DesktopBackend
}

func NewBridge(core *backend.DesktopBackend) *Bridge {
	return &Bridge{core: core}
}

func (b *Bridge) Platform() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

func (b *Bridge) AppVersion() string { return protocol.AppVersion }

func (b *Bridge) ProjectRepository() string { return protocol.DesktopRepository() }

func (b *Bridge) MainWindowActive(ctx context.Context) bool {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	return window != nil && window.Name() == "main" && window.IsVisible() && !window.IsMinimised() && window.IsFocused()
}

func (b *Bridge) GetCoreEndpoint(ctx context.Context) *protocol.CoreEndpoint {
	endpoint, err := b.core.Endpoint(ctx)
	if err != nil {
		log.Printf("Go core: %v", err)
		return nil
	}
	return &endpoint
}

func (b *Bridge) BackendLocation(ctx context.Context) backend.LocationState { return b.core.State(ctx) }

func (b *Bridge) BackendAccess() backend.LocationAccess { return b.core.Access() }

func (b *Bridge) SetBackendLocation(ctx context.Context, location backend.Location) bool {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || window.Name() != "main" {
		return false
	}
	restarted, err := b.core.ChangeLocation(location)
	if err != nil {
		log.Printf("Backend location: %v", err)
		return false
	}
	if restarted {
		go application.Get().Quit()
	}
	return true
}
