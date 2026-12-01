package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cdpBrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"golang.org/x/net/publicsuffix"
	"helico/internal/protocol"
)

type pluginPartition struct {
	mu       sync.Mutex
	dir      string
	engine   *Engine
	requests context.Context
	stop     context.CancelFunc
	tabID    string
}

func (partition *pluginPartition) close() {
	partition.mu.Lock()
	defer partition.mu.Unlock()
	partition.closeEngine()
}

func (partition *pluginPartition) closeEngine() {
	if partition.stop != nil {
		partition.stop()
	}
	if partition.engine != nil {
		_ = partition.engine.Close()
		partition.engine = nil
	}
}

func (host *Host) pluginSession(ctx context.Context, raw json.RawMessage) (protocol.PluginBrowserResult, error) {
	var result protocol.PluginBrowserResult
	var call protocol.PluginBrowserCall
	if json.Unmarshal(raw, &call) != nil {
		return result, invalidAction()
	}
	address, err := call.Validate()
	if err != nil {
		return result, &HostError{Reason: "plugin-site-denied", Message: err.Error()}
	}
	host.mu.Lock()
	if host.closing || host.executable == "" {
		host.mu.Unlock()
		return result, &HostError{Reason: "browser-unavailable", Message: "Chromium is unavailable"}
	}
	partition := host.plugins[call.Key]
	if partition == nil {
		dir := filepath.Join(filepath.Dir(host.profile), "plugin-profiles", call.Key)
		partition = &pluginPartition{dir: dir}
		host.plugins[call.Key] = partition
	}
	host.mu.Unlock()
	partition.mu.Lock()
	engine, requestCtx, result, err := host.preparePluginSession(ctx, partition, call)
	partition.mu.Unlock()
	if err != nil || engine == nil {
		return result, err
	}
	timeoutMS := 12_000
	if call.Request.TimeoutMS != nil {
		timeoutMS = *call.Request.TimeoutMS
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	if err := requestCtx.Err(); err != nil {
		cancel()
	}
	return host.pluginRequest(ctx, engine, call, address)
}

// Only a prepared credentialed request returns an engine. The other operations complete here.
func (host *Host) preparePluginSession(ctx context.Context, partition *pluginPartition, call protocol.PluginBrowserCall) (*Engine, context.Context, protocol.PluginBrowserResult, error) {
	var result protocol.PluginBrowserResult
	if call.Request.Action == "disconnect" {
		if tab, err := host.get(partition.tabID); err == nil {
			host.closeTab(tab)
		}
		partition.tabID = ""
		partition.closeEngine()
		return nil, nil, result, os.RemoveAll(partition.dir)
	}
	if partition.engine == nil || partition.engine.ctx.Err() != nil {
		if call.Request.Action != "open" {
			if _, err := os.Stat(partition.dir); errors.Is(err, os.ErrNotExist) {
				if call.Request.Action == "status" {
					return nil, nil, result, nil
				}
				return nil, nil, result, &HostError{Reason: "plugin-login-required", Message: "sign in to the site in the browser first"}
			}
		}
		partition.closeEngine()
		engine, err := openEngine(host.ctx, host.executable, partition.dir, "", host.engineOpts...)
		if err != nil {
			return nil, nil, result, err
		}
		partition.engine = engine
		partition.requests, partition.stop = context.WithCancel(host.ctx)
	}
	engine := partition.engine
	if call.Request.Action == "open" {
		tab, err := host.get(partition.tabID)
		if err != nil {
			opened, err := host.openTab(ctx, engine, nil, "", nil, call.Key)
			if err != nil {
				return nil, nil, result, err
			}
			partition.tabID = opened.Tab.ID
			tab, err = host.get(partition.tabID)
			if err != nil {
				return nil, nil, result, err
			}
		}
		go func() {
			select {
			case tab.actions <- struct{}{}:
				defer func() { <-tab.actions }()
			case <-tab.page.ctx.Done():
				return
			}
			navCtx, cancel := context.WithTimeout(tab.page.ctx, 35*time.Second)
			defer cancel()
			_, _ = host.navigate(navCtx, tab, call.Site.LoginURL(), "")
		}()
		return nil, nil, protocol.PluginBrowserResult{Connected: true, TabID: partition.tabID}, nil
	}
	cookies, err := pluginCookies(ctx, engine, call.Site.Origin+"/")
	if err != nil {
		return nil, nil, result, err
	}
	result.Connected = len(cookies) != 0
	if call.Request.Action == "status" {
		return nil, nil, result, nil
	}
	if !result.Connected {
		return nil, nil, result, &HostError{Reason: "plugin-login-required", Message: "sign in to the site in the browser first"}
	}
	return engine, partition.requests, result, nil
}

func pluginCookies(ctx context.Context, engine *Engine, address string) ([]*network.Cookie, error) {
	result, err := cdp.Call(ctx, chromedp.FromContext(engine.ctx).Target, network.GetCookies, network.GetCookiesParams{URLs: []string{address}})
	return result.Cookies, err
}

func (host *Host) pluginRequest(ctx context.Context, engine *Engine, call protocol.PluginBrowserCall, address string) (protocol.PluginBrowserResult, error) {
	var result protocol.PluginBrowserResult
	var body io.Reader
	input := call.Request
	if input.Body != nil {
		body = strings.NewReader(*input.Body)
		if input.BodyEncoding == "base64" {
			decoded, err := base64.StdEncoding.DecodeString(*input.Body)
			if err != nil {
				return result, invalidAction()
			}
			body = bytes.NewReader(decoded)
		}
	}
	req, err := http.NewRequestWithContext(ctx, input.Method, address, body)
	if err != nil {
		return result, invalidAction()
	}
	for name, value := range input.Headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Referer", call.Site.Origin+"/")
	req.Header.Set("Cache-Control", "no-store")
	if input.Method == "POST" {
		req.Header.Set("Origin", call.Site.Origin)
	}
	version, err := cdp.Call(ctx, chromedp.FromContext(engine.ctx).Browser, cdpBrowser.GetVersion, cdp.Empty{})
	if err != nil {
		return result, err
	}
	req.Header.Set("User-Agent", version.UserAgent)
	cookies, err := pluginCookies(ctx, engine, address)
	if err != nil {
		return result, err
	}
	for _, cookie := range cookies {
		if cookie != nil && cookie.PartitionKey == nil {
			req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		}
	}
	client := http.Client{Transport: host.plugHTTP, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return result, &HostError{Reason: "plugin-request-cancelled", Message: "the browser request was cancelled or timed out"}
		}
		return result, &HostError{Reason: "plugin-request-failed", Message: "the browser request failed"}
	}
	defer response.Body.Close()
	read := &protocol.PluginBrowserResponse{Status: response.StatusCode, Headers: make(map[string]string)}
	for _, header := range []string{"content-type", "location", "retry-after", "cf-mitigated", "cf-ray", "discourse-rate-limit-error-code"} {
		if value := response.Header.Get(header); value != "" {
			read.Headers[header] = value
		}
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 && read.Headers["location"] != "" {
		if redirect, err := response.Location(); err == nil {
			read.Headers["location"] = redirect.String()
		}
	} else {
		data, err := io.ReadAll(io.LimitReader(response.Body, protocol.MaxPluginBrowserBody+1))
		if err != nil {
			if ctx.Err() != nil {
				return result, &HostError{Reason: "plugin-request-cancelled", Message: "the browser request was cancelled or timed out"}
			}
			return result, &HostError{Reason: "plugin-request-failed", Message: "the site response was interrupted"}
		}
		if len(data) > protocol.MaxPluginBrowserBody {
			return result, &HostError{Reason: "plugin-response-large", Message: "the site response exceeds 4 MiB"}
		}
		read.Body = string(data)
	}
	savePluginCookies(ctx, engine, req, response.Cookies())
	return protocol.PluginBrowserResult{Connected: true, Response: read}, nil
}

func savePluginCookies(ctx context.Context, engine *Engine, request *http.Request, received []*http.Cookie) {
	host := request.URL.Hostname()
	target := chromedp.FromContext(engine.ctx).Target
	for _, cookie := range received {
		domain := strings.ToLower(strings.TrimPrefix(cookie.Domain, "."))
		if domain != "" {
			suffix, _ := publicsuffix.PublicSuffix(domain)
			if host != domain && (!strings.HasSuffix(host, "."+domain) || suffix == domain || net.ParseIP(host) != nil) {
				continue
			}
			if host != suffix && net.ParseIP(host) == nil {
				domain = "." + domain
			} else {
				domain = ""
			}
		}
		params := network.SetCookieParams{Name: cookie.Name, Value: cookie.Value, Domain: domain, Path: cookie.Path,
			URL: request.URL.String(), HTTPOnly: &cookie.HttpOnly, Secure: &cookie.Secure}
		expires := cookie.Expires
		if cookie.MaxAge < 0 {
			expires = time.Now().Add(-time.Hour)
		} else if cookie.MaxAge > 0 {
			expires = time.Now().Add(time.Duration(min(cookie.MaxAge, 400*24*60*60)) * time.Second)
		}
		if !expires.IsZero() {
			params.Expires = cdp.TimeSinceEpoch(expires.Unix())
		}
		switch cookie.SameSite {
		case http.SameSiteLaxMode:
			params.SameSite = network.CookieSameSiteLax
		case http.SameSiteStrictMode:
			params.SameSite = network.CookieSameSiteStrict
		case http.SameSiteNoneMode:
			params.SameSite = network.CookieSameSiteNone
		}
		_, _ = cdp.Call(ctx, target, network.SetCookie, params)
	}
}
