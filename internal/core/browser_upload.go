package core

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"helico/internal/browser"
	"helico/internal/protocol"
)

var browserUploadTypes = map[string]string{
	".txt": "text/plain", ".md": "text/markdown", ".csv": "text/csv",
	".json": "application/json", ".html": "text/html", ".xml": "application/xml",
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg",
	".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".svg": "image/svg+xml", ".avif": "image/avif", ".zip": "application/zip",
	".mp4": "video/mp4", ".mp3": "audio/mpeg", ".doc": "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls":  "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

// The core and the browser host may be on different machines.
func browserUploadFiles(ctx context.Context, paths []string) ([]browser.UploadFile, error) {
	files := make([]browser.UploadFile, 0, len(paths))
	remaining := int64(browser.MaxUploadBytes)
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !filepath.IsAbs(path) || len(utf16.Encode([]rune(path))) > 32_768 {
			return nil, protocol.Reject("browser-upload-file", "upload files must use absolute paths")
		}
		name := filepath.Base(path)
		if !browser.ValidUploadName(name) {
			return nil, protocol.Reject("browser-upload-file", "invalid upload filename")
		}
		data, err := readBrowserUpload(path, remaining)
		if err != nil {
			return nil, err
		}
		contentType := browserUploadTypes[strings.ToLower(filepath.Ext(name))]
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		files = append(files, browser.UploadFile{Name: name, MIMEType: contentType, Data: data})
		remaining -= int64(len(data))
	}
	return files, nil
}

func readBrowserUpload(path string, remaining int64) ([]byte, error) {
	notReadable := func() error {
		return protocol.Reject("browser-upload-file", fmt.Sprintf("cannot read a regular upload file: %s", path))
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, notReadable()
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, notReadable()
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, notReadable()
	}
	if info.Size() <= remaining {
		data, err := io.ReadAll(io.LimitReader(file, remaining+1))
		if err != nil {
			return nil, notReadable()
		}
		if int64(len(data)) <= remaining {
			return data, nil
		}
	}
	return nil, protocol.Reject("browser-upload-too-large", "uploads are limited to 20 MiB per request")
}
