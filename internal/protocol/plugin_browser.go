package protocol

import (
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const MaxPluginBrowserBody = 4 << 20

var pluginBrowserID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
var pluginBrowserKey = regexp.MustCompile(`^[0-9a-f]{64}$`)

type PluginBrowserSite struct {
	ID             string   `json:"id"`
	Origin         string   `json:"origin"`
	RequestOrigins []string `json:"requestOrigins,omitempty"`
	LoginPath      string   `json:"loginPath"`
}

type PluginBrowserRequest struct {
	Action       string            `json:"action"`
	Site         string            `json:"site"`
	Path         string            `json:"path,omitempty"`
	Origin       string            `json:"origin,omitempty"`
	TimeoutMS    *int              `json:"timeoutMs,omitempty"`
	Method       string            `json:"method,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	BodyEncoding string            `json:"bodyEncoding,omitempty"`
	Body         *string           `json:"body,omitempty"`
}

type PluginBrowserCall struct {
	Key     string               `json:"key"`
	Site    PluginBrowserSite    `json:"site"`
	Request PluginBrowserRequest `json:"request"`
}

type PluginBrowserResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type PluginBrowserResult struct {
	Connected bool                   `json:"connected"`
	TabID     string                 `json:"tabId,omitempty"`
	Response  *PluginBrowserResponse `json:"response,omitempty"`
}

func (site PluginBrowserSite) Valid() bool {
	if !pluginBrowserID.MatchString(site.ID) || !validPluginOrigin(site.Origin) ||
		len(site.RequestOrigins) > 8 || pluginBrowserURL(site.Origin, site.LoginPath) == "" {
		return false
	}
	for _, extra := range site.RequestOrigins {
		if !validPluginOrigin(extra) {
			return false
		}
	}
	return true
}

func (site PluginBrowserSite) LoginURL() string { return pluginBrowserURL(site.Origin, site.LoginPath) }

func validPluginOrigin(origin string) bool {
	address, err := url.Parse(origin)
	return err == nil && address.Hostname() != "" && address.Scheme == "https" && address.User == nil &&
		"https://"+strings.ToLower(address.Host) == origin && address.Port() != "443" &&
		!strings.ContainsAny(origin, "\\\r\n\t\x00") && len(origin) <= 300
}

func pluginBrowserURL(origin, relative string) string {
	if !strings.HasPrefix(relative, "/") || strings.HasPrefix(relative, "//") ||
		len(relative) > 4096 || strings.ContainsAny(relative, "\\\r\n\t\x00") {
		return ""
	}
	address, err := url.Parse(origin + relative)
	if err != nil || address.User != nil || address.Scheme+"://"+address.Host != origin {
		return ""
	}
	return address.String()
}

func (call *PluginBrowserCall) Validate() (string, error) {
	req := &call.Request
	if !pluginBrowserKey.MatchString(call.Key) || !call.Site.Valid() || req.Site != call.Site.ID {
		return "", errors.New("the plugin did not declare this browser site")
	}
	switch req.Action {
	case "open", "status", "disconnect":
		return "", nil
	case "request":
	default:
		return "", errors.New("invalid plugin browser action")
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	if req.Method != "POST" && req.Method != "GET" || req.Method == "GET" && req.Body != nil ||
		req.TimeoutMS != nil && (*req.TimeoutMS < 1000 || *req.TimeoutMS > 40_000) {
		return "", errors.New("invalid plugin browser request method, body, or timeout")
	}
	if req.BodyEncoding != "" && req.BodyEncoding != "text" && req.BodyEncoding != "base64" || req.Body != nil && len(*req.Body) > MaxPluginBrowserBody {
		return "", errors.New("invalid plugin browser request body")
	}
	if req.BodyEncoding == "base64" && req.Body != nil {
		if _, err := base64.StdEncoding.Strict().DecodeString(*req.Body); err != nil {
			return "", errors.New("invalid base64 body")
		}
	}
	for name, value := range req.Headers {
		switch strings.ToLower(name) {
		case "accept", "content-type", "x-csrf-token", "x-requested-with", "x-shared-session-key", "discourse-present", "dont-chunk":
		default:
			return "", errors.New("this plugin request header is not allowed")
		}
		if len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			return "", errors.New("invalid plugin request header")
		}
	}
	origin := req.Origin
	if origin == "" {
		origin = call.Site.Origin
	}
	if origin != call.Site.Origin && !slices.Contains(call.Site.RequestOrigins, origin) {
		return "", errors.New("plugin requests must stay on the declared site")
	}
	address := pluginBrowserURL(origin, req.Path)
	if address == "" {
		return "", errors.New("invalid plugin browser URL")
	}
	return address, nil
}
