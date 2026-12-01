package desktop

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"helico/internal/protocol"
	"helico/internal/update"
)

type Updates struct {
	updater *update.Updater
	ctx     context.Context
}

func NewUpdates(home string) *Updates {
	service := &Updates{}
	api := os.Getenv("HELICO_UPDATE_API")
	repository := protocol.DesktopRepository()
	if repository == "" {
		return service
	}
	image := ""
	if runtime.GOOS == "linux" {
		if value := os.Getenv("APPIMAGE"); filepath.IsAbs(value) {
			image = value
		}
	}
	exe, _ := os.Executable()
	packaged := image != "" || strings.Contains(exe, ".app/Contents/MacOS/") ||
		strings.HasPrefix(exe, "/opt/helico/versions/")
	if runtime.GOOS == "windows" {
		base := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
		_, err := os.Stat(filepath.Join(base, "Uninstall helico.exe"))
		packaged = err == nil
	}
	if !packaged && api == "" {
		return service
	}
	options := update.Options{
		Version: protocol.AppVersion, Home: home, API: api, Repository: repository, AppImage: image != "",
		Publish: func(state update.State) {
			if app := application.Get(); app != nil {
				if main, ok := app.Window.GetByName("main"); ok {
					main.EmitEvent("helico:app-update", state)
				}
			}
		},
	}
	if image != "" {
		options.Install = func(ctx context.Context, file, _ string) error {
			if err := update.ReplaceAppImage(ctx, image, file, updateArgs()); err != nil {
				return err
			}
			quitForUpdate()
			return nil
		}
	}
	if bundle := update.WritableMacBundle(exe); bundle != "" {
		options.Install = func(ctx context.Context, file, _ string) error {
			if err := update.ReplaceMacBundle(ctx, bundle, file, updateArgs()); err != nil {
				return err
			}
			quitForUpdate()
			return nil
		}
	}
	if runtime.GOOS == "windows" && packaged {
		options.Install = func(_ context.Context, file, _ string) error {
			if err := update.LaunchWindowsInstaller(file); err != nil {
				return err
			}
			quitForUpdate()
			return nil
		}
	}
	var err error
	service.updater, err = update.New(options)
	if err != nil {
		log.Printf("App update: %v", err)
	}
	return service
}

func updateArgs() []string {
	args := slices.DeleteFunc(slices.Clone(os.Args[1:]), func(arg string) bool { return arg == "--activate-installed-update" })
	return append(args, "--activate-installed-update")
}

func quitForUpdate() {
	if app := application.Get(); app != nil {
		go app.Quit()
	}
}

func (u *Updates) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	u.ctx = ctx
	if u.updater != nil {
		go u.updater.Run(ctx)
	}
	return nil
}

func (u *Updates) UpdateState() *update.State {
	if u.updater == nil {
		return nil
	}
	state := u.updater.State()
	return &state
}

func (u *Updates) CheckForUpdate(ctx context.Context) {
	if u.updater != nil && updateMain(ctx) {
		u.updater.Check(u.ctx)
	}
}

func (u *Updates) InstallUpdate(ctx context.Context) error {
	if u.updater != nil && updateMain(ctx) {
		return u.updater.Install(u.ctx)
	}
	return nil
}

func (u *Updates) SkipUpdate(ctx context.Context, version *string) error {
	if u.updater != nil && updateMain(ctx) {
		return u.updater.Save(nil, nil, &version)
	}
	return nil
}

func (u *Updates) SetUpdateAutomatic(ctx context.Context, automatic bool) error {
	if u.updater == nil || !updateMain(ctx) {
		return nil
	}
	if err := u.updater.Save(&automatic, nil, nil); err != nil {
		return err
	}
	if automatic {
		go u.updater.Check(u.ctx)
	}
	return nil
}

func (u *Updates) SetUpdatePrerelease(ctx context.Context, prerelease bool) error {
	if u.updater == nil || !updateMain(ctx) {
		return nil
	}
	return u.updater.SetPrerelease(u.ctx, prerelease)
}

func updateMain(ctx context.Context) bool {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	return window != nil && window.Name() == "main"
}
