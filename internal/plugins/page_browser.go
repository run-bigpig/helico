package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
)

type BrowserSession func(context.Context, protocol.PluginBrowserCall) (protocol.PluginBrowserResult, error)

type pageBrowser struct {
	manifest manifest
	root     string
	call     BrowserSession
}

func (pageBrowser) Notify(context.Context, json.RawMessage) error {
	return errors.New("notifications are unavailable for plugin page calls")
}

func (pageBrowser) Prompt(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("prompts are unavailable for plugin page calls")
}

func (host pageBrowser) Browser(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var request protocol.PluginBrowserRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	for _, site := range host.manifest.BrowserSites {
		if site.ID != request.Site {
			continue
		}
		sum := sha256.Sum256([]byte(host.root + "\x00" + host.manifest.ID + "\x00" + site.ID + "\x00" + site.Origin))
		call := protocol.PluginBrowserCall{Key: hex.EncodeToString(sum[:]), Site: site, Request: request}
		if _, err := call.Validate(); err != nil {
			return nil, &plugin.Problem{Code: "plugin-site-denied", Message: err.Error()}
		}
		if host.call == nil {
			return nil, errors.New("the desktop browser is unavailable")
		}
		result, err := host.call(ctx, call)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	return nil, &plugin.Problem{Code: "plugin-site-denied", Message: "the plugin did not declare this browser site"}
}
