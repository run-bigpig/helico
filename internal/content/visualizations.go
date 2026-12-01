package content

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const visualizationResources = "blob: data: https://persistent.oaistatic.com/plugins/visualize/ https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://esm.sh https://fonts.bunny.net https://fonts.googleapis.com https://fonts.gstatic.com https://unpkg.com"
const visualizationPolicy = "default-src 'none'; sandbox allow-scripts; script-src 'unsafe-inline' " + visualizationResources +
	"; style-src 'unsafe-inline' " + visualizationResources + "; img-src " + visualizationResources +
	"; font-src " + visualizationResources + "; media-src " + visualizationResources +
	"; connect-src blob: data:; worker-src blob:; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"

type visualizationPage struct {
	owner    uint
	document string
}

func (pages *PluginPages) CreateVisualization(ctx context.Context, document string) (string, error) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	if window == nil || window.Name() != "main" {
		return "", errors.New("visualizations require the main window")
	}
	if len(document) > 6_000_000 {
		return "", errors.New("visualization document is larger than 6 MB")
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	total := len(document)
	for _, page := range pages.visualizations {
		if page.owner == window.ID() {
			total += len(page.document)
		}
	}
	if total > 32_000_000 {
		return "", errors.New("registered visualizations are larger than 32 MB")
	}
	id := uuid.NewString()
	pages.visualizations[id] = visualizationPage{owner: window.ID(), document: document}
	return "http://" + pages.authority + "/visualization/" + id, nil
}

func (pages *PluginPages) RemoveVisualization(ctx context.Context, address string) {
	window, _ := ctx.Value(application.WindowKey).(*application.WebviewWindow)
	parsed, err := url.Parse(address)
	if window == nil || window.Name() != "main" || err != nil || parsed.Scheme != "http" || parsed.Host != pages.authority {
		return
	}
	id, valid := visualizationID(parsed.Path)
	if !valid {
		return
	}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if page, found := pages.visualizations[id]; found && page.owner == window.ID() {
		delete(pages.visualizations, id)
	}
}

func visualizationID(path string) (string, bool) {
	id, found := strings.CutPrefix(path, "/visualization/")
	return id, found && len(id) == 36 && uuid.Validate(id) == nil
}

func (pages *PluginPages) serveVisualization(response http.ResponseWriter, request *http.Request) bool {
	id, valid := visualizationID(request.URL.Path)
	if !valid {
		return false
	}
	pages.mu.RLock()
	page, found := pages.visualizations[id]
	pages.mu.RUnlock()
	if !found {
		return false
	}
	header := response.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", visualizationPolicy)
	_, _ = io.WriteString(response, page.document)
	return true
}
