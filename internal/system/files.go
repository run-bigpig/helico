package system

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"helico/internal/backend"
)

type Files struct{ backend *backend.DesktopBackend }

func OpenLocalFile(path string) error { return openFile(path) }

func RevealLocalFile(ctx context.Context, path string) error { return revealFile(ctx, path) }

func DownloadsDirectory() string {
	if path := systemDownloadsDirectory(); filepath.IsAbs(path) {
		return path
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(home, "Downloads")
	}
	return ""
}

func NewFiles(core *backend.DesktopBackend) *Files { return &Files{backend: core} }

func fileWindow(ctx context.Context) *application.WebviewWindow {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	return window
}

func fileLabel(locale, english, chinese string) string {
	if locale == "en" {
		return english
	}
	return chinese
}

func selectedPath(dialog *application.OpenFileDialogStruct) (*string, error) {
	path, err := dialog.PromptForSingleSelection()
	// Wails' Windows file dialog reports cancellation via its internal cfd package.
	if err != nil && err.Error() == "cancelled by user" {
		return nil, nil
	}
	if err != nil || path == "" {
		return nil, err
	}
	return &path, nil
}

func (f *Files) PickFolder(ctx context.Context, defaultPath, title, locale string) (*string, error) {
	window := fileWindow(ctx)
	if window == nil {
		return nil, nil
	}
	if title == "" {
		title = fileLabel(locale, "Choose code repository", "选择代码仓库")
	}
	dialog := application.Get().Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).
		AttachToWindow(window).SetTitle(title)
	start := f.backend.FromBackendPath(defaultPath)
	if start == "" {
		start = f.backend.DialogStart()
	}
	if filepath.IsAbs(start) && !strings.ContainsRune(start, 0) {
		dialog.SetDirectory(start)
	}
	return f.picked(dialog)
}

func (f *Files) PickPlugin(ctx context.Context, kind, locale string) (*string, error) {
	window := fileWindow(ctx)
	if window == nil {
		return nil, nil
	}
	dialog := application.Get().Dialog.OpenFile().AttachToWindow(window)
	switch kind {
	case "directory":
		dialog.CanChooseDirectories(true).CanChooseFiles(false).
			SetTitle(fileLabel(locale, "Choose plugin directory", "选择插件目录"))
	case "zip":
		dialog.CanChooseFiles(true).CanChooseDirectories(false).
			SetTitle(fileLabel(locale, "Choose plugin ZIP", "选择插件 ZIP")).
			AddFilter(fileLabel(locale, "Plugin ZIP", "插件 ZIP"), "*.zip")
	default:
		return nil, nil
	}
	return f.picked(dialog)
}

func (f *Files) picked(dialog *application.OpenFileDialogStruct) (*string, error) {
	local, err := selectedPath(dialog)
	if local == nil || err != nil {
		return local, err
	}
	remote := f.backend.ToBackendPath(*local)
	if remote == "" {
		return nil, nil
	}
	return &remote, nil
}

func (f *Files) RevealFile(ctx context.Context, candidates []string) *string {
	if fileWindow(ctx) == nil {
		return nil
	}
	for _, candidate := range candidates[:min(20, len(candidates))] {
		path := f.backend.FromBackendPath(candidate)
		if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
			home, err := os.UserHomeDir()
			if err != nil {
				continue
			}
			path = filepath.Join(home, path[min(len(path), 2):])
		}
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		_ = revealFile(ctx, path)
		named := f.backend.ToBackendPath(path)
		return &named
	}
	return nil
}

func (f *Files) OpenFile(ctx context.Context, named, locale string) string {
	invalid := fileLabel(locale, "Invalid file path", "文件路径无效")
	if fileWindow(ctx) == nil || strings.ContainsRune(named, 0) {
		return invalid
	}
	if !f.backend.Access().FilesHere {
		if !path.IsAbs(named) {
			return invalid
		}
		local, err := f.backend.CopyForOpen(ctx, named)
		switch {
		case errors.Is(err, backend.ErrRemoteNotFile):
			return fileLabel(locale, "A folder on the server cannot be opened on this computer", "服务器上的文件夹不能在这台电脑上打开")
		case errors.Is(err, backend.ErrRemoteTooLarge):
			return fileLabel(locale, "The file is over 100 MB, too large to open from the server", "文件超过 100 MB，不能从服务器上打开")
		case err == nil:
			if openFile(local) == nil {
				return ""
			}
		}
		return fileLabel(locale, "Cannot open file: ", "无法打开文件：") + named
	}
	local := f.backend.FromBackendPath(named)
	if !filepath.IsAbs(local) {
		return invalid
	}
	info, err := os.Stat(local)
	if err == nil {
		if !info.Mode().IsRegular() && !info.IsDir() {
			return fileLabel(locale, "This file cannot be opened", "不支持打开此文件")
		}
		if err = openFile(local); err == nil {
			return ""
		}
	}
	return fileLabel(locale, "Cannot open file: ", "无法打开文件：") + local
}
