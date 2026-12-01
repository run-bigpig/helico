//go:build !darwin

package system

import "github.com/wailsapp/wails/v3/pkg/application"

func bindFileURLDrops(*application.WebviewWindow) {}
