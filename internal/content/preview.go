package content

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

type previewBackend interface {
	PreviewPath(name string) (directory, base string, err error)
	ReadPreview(ctx context.Context, directory, relative string) ([]byte, error)
}

type previewGrant struct {
	owner     uint
	directory string
	entry     string
	html      *string
}

const maxPreviewsPerWindow = 512

// A detached panel can close before React releases its live frames.
func BindPreviewWindow(pages *PluginPages, window *application.WebviewWindow) {
	if window.Name() != "main" && !strings.HasPrefix(window.Name(), "panel-") {
		return
	}
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		pages.mu.Lock()
		defer pages.mu.Unlock()
		maps.DeleteFunc(pages.previews, func(_ string, grant previewGrant) bool { return grant.owner == window.ID() })
	})
}

//go:embed preview_media.js
var previewMediaScript []byte

//go:embed preview_scrollbars.css
var previewScrollbars []byte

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
	body := make([]byte, 0, len(html)+len(previewMediaScript)+len(previewScrollbars)+32)
	body = append(body, html[:at]...)
	body = append(body, "<style>"...)
	body = append(body, previewScrollbars...)
	body = append(body, "</style>"...)
	body = append(body, "<script>"...)
	body = append(body, previewMediaScript...)
	body = append(body, "</script>"...)
	return append(body, html[at:]...)
}

func (pages *PluginPages) CreatePreview(ctx context.Context, file string) (string, error) {
	return pages.createPreview(ctx, file, nil)
}

// An editor buffer keeps the file's relative assets. A chat snippet has no filesystem root.
func (pages *PluginPages) CreateHTMLPreview(ctx context.Context, file, html string) (string, error) {
	if len(html) > maxPageBytes {
		return "", errors.New("HTML preview is larger than 8 MiB")
	}
	return pages.createPreview(ctx, file, &html)
}

func (pages *PluginPages) createPreview(ctx context.Context, file string, html *string) (string, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || window.Name() != "main" && !strings.HasPrefix(window.Name(), "panel-") {
		return "", errors.New("preview requires an application window")
	}
	if len(file) > 32768 || file == "" && html == nil {
		return "", errors.New("invalid preview path")
	}
	grant := previewGrant{owner: window.ID(), entry: "index.html", html: html}
	if file != "" {
		directory, filename, err := pages.previewBackend.PreviewPath(file)
		if err != nil || !pagePath(filename) {
			return "", errors.New("invalid preview path")
		}
		if ext := strings.ToLower(path.Ext(filename)); html != nil && ext != ".html" && ext != ".htm" {
			return "", errors.New("expected an HTML file")
		}
		grant.directory, grant.entry = directory, filename
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	count, total := 0, 0
	for _, existing := range pages.previews {
		if existing.owner == grant.owner {
			count++
			if existing.html != nil {
				total += len(*existing.html)
			}
		}
	}
	if count >= maxPreviewsPerWindow {
		return "", errors.New("too many open previews")
	}
	if html != nil && total+len(*html) > maxOwnerBytes {
		return "", errors.New("open HTML previews exceed 32 MiB")
	}
	id := uuid.NewString()
	pages.previews[id] = grant
	address := url.URL{Scheme: "http", Host: pages.authority, Path: "/preview/" + id + "/" + grant.entry}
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
	var data []byte
	switch {
	case grant.html != nil && file == grant.entry:
		data = []byte(*grant.html)
	case grant.directory != "":
		ctx, cancel := context.WithTimeout(request.Context(), 12*time.Second)
		defer cancel()
		var err error
		data, err = pages.previewBackend.ReadPreview(ctx, grant.directory, file)
		if err != nil {
			http.NotFound(response, request)
			return true
		}
	default:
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
