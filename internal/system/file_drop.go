package system

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"helico/internal/backend"
	"helico/internal/protocol"
)

type LocalDropFile struct {
	LocalPath string `json:"localPath"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
	MIME      string `json:"mime"`
	Size      int64  `json:"size"`
}

type fileDrop struct {
	Target string          `json:"target"`
	X      int             `json:"x"`
	Y      int             `json:"y"`
	Files  []LocalDropFile `json:"files"`
}

type DropTransfer struct {
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

func BindFileDrops(window *application.WebviewWindow, files *Files) {
	bindFileURLDrops(window)
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		context := event.Context()
		target := context.DropTargetDetails()
		if target == nil || target.ElementID == "" || len(context.DroppedFiles()) == 0 {
			return
		}
		entries := files.localDropFiles(context.DroppedFiles())
		if len(entries) == 0 {
			return
		}
		window.DispatchWailsEvent(&application.CustomEvent{
			Name: "helico:file-drop", Sender: window.Name(),
			Data: fileDrop{Target: target.ElementID, X: target.X, Y: target.Y, Files: entries},
		})
	})
}

func (f *Files) localDropFiles(paths []string) []LocalDropFile {
	files := make([]LocalDropFile, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		entry := LocalDropFile{LocalPath: path, Path: f.backend.ToBackendPath(path), Name: filepath.Base(path), Directory: info.IsDir()}
		if !entry.Directory {
			entry.MIME, entry.Size = dropImageMIME(path), info.Size()
		}
		files = append(files, entry)
	}
	return files
}

func (f *Files) PickLocalFiles(ctx context.Context, locale string) ([]LocalDropFile, error) {
	window := fileWindow(ctx)
	if window == nil {
		return nil, nil
	}
	dialog := application.Get().Dialog.OpenFile().AttachToWindow(window).CanChooseFiles(true).CanChooseDirectories(false).
		SetTitle(fileLabel(locale, "Add files", "添加文件"))
	if start := f.backend.DialogStart(); filepath.IsAbs(start) {
		dialog.SetDirectory(start)
	}
	paths, err := dialog.PromptForMultipleSelection()
	if err != nil {
		if err.Error() == "cancelled by user" {
			return nil, nil
		}
		return nil, err
	}
	return f.localDropFiles(paths), nil
}

func dropImageMIME(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg", ".jfif":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

func (f *Files) ReadLocalDropImage(ctx context.Context, path string, offset int64) (string, error) {
	if fileWindow(ctx) == nil || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || offset < 0 || dropImageMIME(path) == "" {
		return "", backend.ErrRemoteMissing
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", backend.ErrRemoteNotFile
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const chunk = 1024 * 1024
	if offset >= info.Size() {
		return "", nil
	}
	data, err := io.ReadAll(io.NewSectionReader(file, offset, min(chunk, info.Size()-offset)))
	return base64.StdEncoding.EncodeToString(data), err
}

func (f *Files) PutDropped(ctx context.Context, local, locale string) DropTransfer {
	if fileWindow(ctx) == nil || !filepath.IsAbs(local) || strings.ContainsAny(local, "\x00\r\n") {
		return DropTransfer{Error: fileLabel(locale, "Invalid file path", "文件路径无效")}
	}
	if f.backend.Access().FilesHere {
		return DropTransfer{Error: fileLabel(locale, "helico reads the files of this computer itself", "helico 能直接读到这台电脑上的文件")}
	}
	path, err := f.backend.PutDropped(ctx, local)
	switch {
	case err == nil:
		return DropTransfer{Path: path}
	case errors.Is(err, backend.ErrRemoteTooLarge):
		return DropTransfer{Error: fileLabel(locale, "Over 100 MB, too large to put on the server", "超过 100 MB，不能放到服务器上")}
	default:
		prefix := fileLabel(locale, "Could not put it on the server: ", "没能放到服务器上：")
		return DropTransfer{Error: prefix + protocol.ClipText(err.Error(), 500)}
	}
}
