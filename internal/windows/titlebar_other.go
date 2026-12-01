//go:build !darwin

package windows

import "github.com/wailsapp/wails/v3/pkg/application"

func (*TitleBar) setCompact(*application.WebviewWindow, bool) {}
func (*TitleBar) bindNative(*application.WebviewWindow)       {}
