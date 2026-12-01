package windows

import (
	"context"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type Theme struct {
	nativeTheme
	current string // Accessed on the UI thread.
}

func (t *Theme) SetTheme(ctx context.Context, theme string) error {
	if callingWindow(ctx) == nil || (theme != "system" && theme != "light" && theme != "dark") {
		return nil
	}
	return application.InvokeSyncWithError(func() error {
		return t.setNativeTheme(theme)
	})
}
