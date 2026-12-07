package system

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// SaveImage writes the original image bytes to a local path chosen by the user,
// including when the conversation's Core runs on SSH or WSL.
func (f *Files) SaveImage(ctx context.Context, filename, encoded, locale string) (bool, error) {
	window := fileWindow(ctx)
	if window == nil {
		return false, errors.New("image save requires a desktop window")
	}
	const maxImageBytes = 64 << 20
	if len(encoded) > base64.StdEncoding.EncodedLen(maxImageBytes) {
		return false, errors.New("image exceeds 64 MB")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return false, errors.New("invalid image data")
	}
	filename = filepath.Base(strings.ReplaceAll(filename, `\`, "/"))
	if filename == "." || filename == "" || strings.ContainsRune(filename, 0) {
		filename = "image.png"
	}
	dialog := application.Get().Dialog.SaveFile().AttachToWindow(window).
		SetMessage(fileLabel(locale, "Save image as", "图片另存为")).SetFilename(filename)
	directory := DownloadsDirectory()
	if info, err := os.Stat(directory); err == nil && info.IsDir() {
		dialog.SetDirectory(directory)
	}
	path, err := dialog.PromptForSingleSelection()
	if err != nil && err.Error() == "cancelled by user" {
		return false, nil
	}
	if err != nil || path == "" {
		return false, err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return false, err
	}
	return true, nil
}
