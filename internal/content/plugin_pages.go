package content

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	maxPageBytes  = 8 * 1024 * 1024
	maxOwnerBytes = 32 * 1024 * 1024
	maxPageFiles  = 256
)

type PageFile struct {
	Path   string `json:"path"`
	Base64 []byte `json:"base64"`
}

type PageBundle struct {
	Entry string     `json:"entry"`
	Files []PageFile `json:"files"`
}

type registeredPage struct {
	owner uint
	files map[string][]byte
	size  int
}

type PluginPages struct {
	authority      string
	mu             sync.RWMutex
	bundles        map[string]registeredPage
	visualizations map[string]visualizationPage
	previews       map[string]previewGrant
	previewBackend previewBackend
}

func NewPluginPages(backend previewBackend) (*PluginPages, func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	pages := &PluginPages{authority: listener.Addr().String(), bundles: make(map[string]registeredPage),
		visualizations: make(map[string]visualizationPage), previews: make(map[string]previewGrant), previewBackend: backend}
	server := &http.Server{
		Handler: http.HandlerFunc(pages.serve), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 20 * time.Second, MaxHeaderBytes: 16 * 1024,
	}
	go func() { _ = server.Serve(listener) }()
	return pages, func() { _ = server.Close() }, nil
}

func pagePath(name string) bool {
	return name != "." && len(name) <= 240 && fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00")
}

func (pages *PluginPages) Create(ctx context.Context, page PageBundle) (string, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || window.Name() != "main" {
		return "", errors.New("plugin pages require the main window")
	}
	if len(page.Files) > maxPageFiles || !pagePath(page.Entry) || path.Ext(page.Entry) != ".html" {
		return "", errors.New("invalid plugin page bundle")
	}
	entry := registeredPage{owner: window.ID(), files: make(map[string][]byte, len(page.Files))}
	for _, file := range page.Files {
		if _, duplicate := entry.files[file.Path]; duplicate || !pagePath(file.Path) {
			return "", errors.New("invalid or duplicate plugin page file")
		}
		entry.size += len(file.Base64)
		if entry.size > maxPageBytes {
			return "", errors.New("plugin page is larger than 8 MiB")
		}
		entry.files[file.Path] = file.Base64
	}
	if _, found := entry.files[page.Entry]; !found {
		return "", errors.New("plugin page entry is missing")
	}
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(secret[:])
	pages.mu.Lock()
	defer pages.mu.Unlock()
	total := entry.size
	for _, existing := range pages.bundles {
		if existing.owner == entry.owner {
			total += existing.size
		}
	}
	if total > maxOwnerBytes {
		return "", errors.New("registered plugin pages are larger than 32 MiB")
	}
	pages.bundles[id] = entry
	address := url.URL{Scheme: "http", Host: pages.authority, Path: "/plugin/" + id + "/" + page.Entry}
	return address.String(), nil
}

func pluginRoute(name string) (id string, file string, ok bool) {
	prefixed, found := strings.CutPrefix(name, "/plugin/")
	if !found {
		return "", "", false
	}
	id, file, found = strings.Cut(prefixed, "/")
	if !found || len(id) != 48 || !pagePath(file) {
		return "", "", false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", "", false
	}
	return id, file, true
}

func (pages *PluginPages) Remove(ctx context.Context, address string) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	parsed, err := url.Parse(address)
	if window == nil || window.Name() != "main" || err != nil || parsed.Scheme != "http" || parsed.Host != pages.authority {
		return
	}
	id, _, ok := pluginRoute(parsed.Path)
	if !ok {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if entry, found := pages.bundles[id]; found && window.ID() == entry.owner {
		delete(pages.bundles, id)
	}
}

var pageTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".json": "application/json", ".svg": "image/svg+xml",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif",
	".txt": "text/plain; charset=utf-8",
}

func (pages *PluginPages) serve(response http.ResponseWriter, request *http.Request) {
	header := response.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if request.Host == pages.authority && request.Method == http.MethodGet &&
		(pages.serveVisualization(response, request) || pages.servePreview(response, request)) {
		return
	}
	id, file, ok := pluginRoute(request.URL.Path)
	contentType := pageTypes[strings.ToLower(path.Ext(file))]
	if request.Host != pages.authority || request.Method != http.MethodGet || !ok || contentType == "" {
		http.NotFound(response, request)
		return
	}
	pages.mu.RLock()
	value, found := pages.bundles[id].files[file]
	pages.mu.RUnlock()
	if !found {
		http.NotFound(response, request)
		return
	}
	own := "http://" + pages.authority + "/plugin/" + id + "/"
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox allow-scripts; script-src "+own+
		"; style-src "+own+" 'unsafe-inline'; img-src "+own+" https: data: blob:; media-src "+own+
		" https:; connect-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none'")
	header.Set("Content-Type", contentType)
	if strings.HasPrefix(contentType, "text/javascript") {
		// Module scripts use CORS because the sandboxed page has an opaque origin.
		header.Set("Access-Control-Allow-Origin", "null")
	}
	_, _ = response.Write(value)
}

func desktopOrigin(origin string) bool {
	return origin == "http://wails.localhost" || origin == "wails://localhost"
}

func ProtectAppAssets(pages *PluginPages) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			response.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; frame-src http://"+pages.authority+
				" helico-preview: helico-visualization:")
			if strings.HasPrefix(request.URL.Path, "/wails/") {
				origin := request.Header.Get("Origin")
				site := request.Header.Get("Sec-Fetch-Site")
				if origin != "" && !desktopOrigin(origin) ||
					site == "cross-site" || site == "same-site" {
					http.Error(response, "Forbidden", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(response, request)
		})
	}
}
