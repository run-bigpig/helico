//go:build !windows && !linux

package windows

import "github.com/wailsapp/wails/v3/pkg/application"

func showNativeMenu(*application.WebviewWindow, bool) {}
