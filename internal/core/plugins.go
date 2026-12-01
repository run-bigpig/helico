package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/browser"
	"helico/internal/plugins"
	"helico/internal/protocol"
)

func (s *Server) startDefaultPluginInstallation() {
	// Queue the default installation ahead of user changes while the core starts serving requests.
	s.pluginWrites.Lock()
	s.sourceWorkers.Go(func() {
		defer s.pluginWrites.Unlock()
		installed, err := s.plugins.InstallDefault(s.ctx)
		if err != nil && s.ctx.Err() == nil {
			log.Printf("Install bundled GitHub plugin: %v", err)
		}
		if installed {
			s.pluginChanged(plugins.DefaultPluginID)
		}
	})
}

func (s *Server) pluginChanged(id string) {
	s.sources.PluginChanged(id)
	if installed, err := s.plugins.List(); err == nil {
		s.broadcast("plugins.changed", map[string]any{"plugins": installed})
	}
	s.sourcesChanged()
}

func (s *Server) pluginCall(ctx context.Context, client *client, method string, params json.RawMessage) (any, error) {
	var input struct {
		ID         string
		Version    string
		Enabled    *bool
		Source     plugins.Origin
		Repository string
		Page       string
		Method     string
		Params     json.RawMessage
	}
	switch method {
	case "plugins.list", "plugins.recommended":
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
	default:
		if _, err := object(params); err != nil || json.Unmarshal(params, &input) != nil {
			return nil, invalid("invalid plugin request")
		}
	}
	var result any
	var err error
	needsID := false
	mutates := false
	switch method {
	case "plugins.update", "plugins.setEnabled", "plugins.rollback", "plugins.uninstall", "plugins.installRecommended":
		needsID, mutates = true, true
	case "plugins.pageFiles", "plugins.pageCall":
		needsID = true
	case "plugins.install":
		mutates = true
	}
	if needsID && (input.ID == "" || len(input.ID) > 120) {
		return nil, invalid("invalid plugin ID")
	}
	if mutates {
		s.pluginWrites.Lock()
		defer s.pluginWrites.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, protocol.Reject("plugin-failed", err.Error())
		}
	}
	switch method {
	case "plugins.list":
		result, err = s.plugins.List()
	case "plugins.recommended":
		result, err = s.plugins.AvailableRecommendations()
	case "plugins.installRecommended":
		result, err = s.plugins.InstallRecommended(ctx, input.ID)
	case "plugins.githubPackages":
		result, err = s.plugins.GitHubPackages(ctx, input.Repository)
	case "plugins.install":
		if input.Source.Kind == "local" && (input.Source.Path == "" || textLength(input.Source.Path) > 4096) {
			return nil, protocol.Reject("plugin-failed", "请选择本机的 Go 插件目录或 ZIP 包")
		}
		result, err = s.plugins.Install(ctx, input.Source)
	case "plugins.update":
		result, err = s.plugins.Update(ctx, input.ID)
	case "plugins.setEnabled":
		if input.Enabled == nil {
			return nil, invalid("enabled must be a boolean")
		}
		result, err = s.plugins.SetEnabled(ctx, input.ID, *input.Enabled)
	case "plugins.rollback":
		if input.Version == "" || len(input.Version) > 80 {
			return nil, invalid("invalid plugin version")
		}
		result, err = s.plugins.Rollback(ctx, input.ID, input.Version)
	case "plugins.uninstall":
		err = s.plugins.Uninstall(input.ID)
		result = map[string]bool{"ok": true}
	case "plugins.pageFiles":
		result, err = s.plugins.PageFiles(input.ID, input.Page)
	case "plugins.pageCall":
		result, err = s.plugins.PageCall(ctx, input.ID, input.Page, input.Method, input.Params,
			func(ctx context.Context, call protocol.PluginBrowserCall) (protocol.PluginBrowserResult, error) {
				var result protocol.PluginBrowserResult
				link := s.browserLink()
				if link == nil {
					return result, &plugin.Problem{Code: "browser-unavailable", Message: "the desktop browser is unavailable"}
				}
				if err := link.Call(ctx, "plugin.session", call, &result); err != nil {
					var failure *browser.HostError
					if errors.As(err, &failure) {
						return result, &plugin.Problem{Code: failure.Reason, Message: failure.Message}
					}
					return result, err
				}
				if ctx.Err() == nil && call.Request.Action == "open" && result.TabID != "" {
					client.send(protocol.Notification{JSONRPC: "2.0", Method: "browser.showTab", Params: map[string]string{"tabId": result.TabID}})
				}
				return result, nil
			})
	}
	if err != nil {
		if method == "plugins.pageFiles" || method == "plugins.pageCall" {
			var problem *plugin.Problem
			if errors.As(err, &problem) {
				return nil, protocol.Reject("source-"+problem.Code, problem.Message)
			}
			return nil, protocol.Reject("source-request-failed", err.Error())
		}
		return nil, protocol.Reject("plugin-failed", err.Error())
	}
	if mutates {
		id := input.ID
		if info, found := result.(plugins.Info); found {
			id = info.ID
		}
		s.pluginChanged(id)
	}
	return result, nil
}
