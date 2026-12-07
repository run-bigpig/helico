package content

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type previewBackend interface {
	PreviewPath(name string) (directory, base string, err error)
	ReadPreview(ctx context.Context, directory, relative string) ([]byte, error)
}

type previewGrant struct {
	owner     uint
	directory string
}

const maxPreviewsPerWindow = 512

//go:embed preview_media.js
var previewMediaScript []byte

var (
	previewDoctype = regexp.MustCompile(`(?is)^(?:\x{FEFF})?(?:\s|<!--.*?-->)*<!doctype[^>]*>`)
	previewHead    = regexp.MustCompile(`(?is)^(?:\s|<!--.*?-->)*(?:<html\b[^>]*>(?:\s|<!--.*?-->)*)?<head\b[^>]*>`)
	previewTypes   = map[string]string{
		".htm": "text/html; charset=utf-8", ".svg": "image/svg+xml", ".ico": "image/x-icon",
		".avif": "image/avif", ".bmp": "image/bmp", ".woff": "font/woff", ".woff2": "font/woff2",
		".ttf": "font/ttf", ".otf": "font/otf", ".mp4": "video/mp4", ".webm": "video/webm",
		".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav",
	}
)

func previewHTML(html []byte) []byte {
	at := 0
	if prefix := previewDoctype.FindIndex(html); prefix != nil {
		at = prefix[1]
	}
	if head := previewHead.FindIndex(html[at:]); head != nil {
		at += head[1]
	}
	body := make([]byte, 0, len(html)+len(previewMediaScript)+17)
	body = append(body, html[:at]...)
	body = append(body, "<script>"...)
	body = append(body, previewMediaScript...)
	body = append(body, "</script>"...)
	return append(body, html[at:]...)
}

func (pages *PluginPages) CreatePreview(ctx context.Context, file string) (string, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || window.Name() != "main" && !strings.HasPrefix(window.Name(), "panel-") {
		return "", errors.New("preview requires an application window")
	}
	if file == "" || len(file) > 32768 {
		return "", errors.New("invalid preview path")
	}
	directory, filename, err := pages.previewBackend.PreviewPath(file)
	if err != nil || !pagePath(filename) {
		return "", errors.New("invalid preview path")
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	count := 0
	for _, grant := range pages.previews {
		if grant.owner == window.ID() {
			count++
		}
	}
	if count >= maxPreviewsPerWindow {
		return "", errors.New("too many open previews")
	}
	id := uuid.NewString()
	pages.previews[id] = previewGrant{owner: window.ID(), directory: directory}
	address := url.URL{Scheme: "http", Host: pages.authority, Path: "/preview/" + id + "/" + filename}
	return address.String(), nil
}

func previewRoute(name string) (id, file string, ok bool) {
	tail, found := strings.CutPrefix(name, "/preview/")
	if !found {
		return "", "", false
	}
	id, file, found = strings.Cut(tail, "/")
	return id, file, found && len(id) == 36 && uuid.Validate(id) == nil && pagePath(file)
}

func (pages *PluginPages) RemovePreview(ctx context.Context, address string) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	parsed, err := url.Parse(address)
	if window == nil || err != nil || parsed.Scheme != "http" || parsed.Host != pages.authority {
		return
	}
	id, _, valid := previewRoute(parsed.Path)
	if !valid {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if grant, found := pages.previews[id]; found && grant.owner == window.ID() {
		delete(pages.previews, id)
	}
}

func (pages *PluginPages) servePreview(response http.ResponseWriter, request *http.Request) bool {
	id, file, valid := previewRoute(request.URL.Path)
	if !valid {
		return false
	}
	pages.mu.RLock()
	grant, found := pages.previews[id]
	pages.mu.RUnlock()
	if !found {
		return false
	}
	ctx, cancel := context.WithTimeout(request.Context(), 12*time.Second)
	defer cancel()
	data, err := pages.previewBackend.ReadPreview(ctx, grant.directory, file)
	if err != nil {
		http.NotFound(response, request)
		return true
	}
	extension := strings.ToLower(path.Ext(file))
	contentType := pageTypes[extension]
	if contentType == "" {
		contentType = previewTypes[extension]
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if strings.HasPrefix(contentType, "text/html") {
		data = previewHTML(data)
	}
	own := "http://" + pages.authority + "/preview/" + id + "/"
	header := response.Header()
	header.Set("Content-Type", contentType)
	// Sandboxed previews have an opaque origin. The desktop renderer also
	// needs to read the bytes of displayed images for chat attachments.
	origin := "null"
	if strings.HasPrefix(contentType, "image/") {
		header.Add("Vary", "Origin")
		if requested := request.Header.Get("Origin"); desktopOrigin(requested) {
			origin = requested
		}
	}
	header.Set("Access-Control-Allow-Origin", origin)
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox allow-scripts; style-src "+own+
		" 'unsafe-inline'; img-src "+own+" data: blob:; font-src "+own+" data:; script-src "+own+
		" 'unsafe-inline'; media-src "+own+" data: blob:; connect-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none'")
	http.ServeContent(response, request, file, time.Time{}, bytes.NewReader(data))
	return true
}
