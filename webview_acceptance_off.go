//go:build !acceptance || (!linux && !darwin && !windows)

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func bindAcceptanceWindow(*application.App, *application.WebviewWindow) {}

func bindAcceptancePopup(*application.App) {}
