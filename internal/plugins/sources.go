package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"helico/internal/protocol"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
)

func (r *Registry) verifyPackage(ctx context.Context, pkg packagedPlugin) error {
	if err := pkg.program.Verify(ctx); err != nil {
		return err
	}
	if r.settings == nil {
		return nil
	}
	for _, raw := range pkg.manifest.Contributes.Sources {
		var source struct {
			ID       string
			Settings []struct {
				Key, Label string
				Required   bool
				Default    *string
			}
		}
		if err := json.Unmarshal(raw, &source); err != nil {
			return err
		}
		configs, err := r.settings(source.ID)
		if err != nil {
			return err
		}
		for _, saved := range configs {
			values := make(map[string]string, len(source.Settings))
			for _, field := range source.Settings {
				if field.Default != nil {
					values[field.Key] = *field.Default
				}
			}
			maps.Copy(values, saved)
			for _, field := range source.Settings {
				if field.Required && values[field.Key] == "" {
					return fmt.Errorf("新版本需要设置 %s，请先配置", field.Label)
				}
			}
			params, err := json.Marshal(map[string]any{"source": source.ID, "settings": values})
			if err != nil {
				return err
			}
			result, err := pkg.program.Run(ctx, pluginv1.Operation_OPERATION_NORMALIZE_SETTINGS, params, nil)
			if err != nil {
				return err
			}
			var normalized map[string]string
			if json.Unmarshal(result, &normalized) != nil || normalized == nil || !maps.Equal(normalized, values) {
				return errors.New("新版本会改变已有来源设置")
			}
		}
	}
	return nil
}

type Source struct {
	InboxFilters *protocol.SourceInboxFilters `json:"inboxFilters,omitempty"`
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Settings     []json.RawMessage            `json:"settings"`
	CommentSync  int                          `json:"commentSync"`
	PluginID     string                       `json:"-"`
	Version      string                       `json:"-"`
	Tools        []plugin.Tool                `json:"-"`
	Environment  bool                         `json:"-"`
}

func (r *Registry) Sources() ([]Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return nil, err
	}
	result := []Source{}
	for _, raw := range saved.Plugins {
		var record installed
		var entry manifest
		if json.Unmarshal(raw, &record) != nil || json.Unmarshal(record.Manifest, &entry) != nil ||
			!record.Enabled || entry.Entry.Runtime != "go" || record.Hashes[entry.Version] == "" {
			continue
		}
		for _, declaration := range entry.Contributes.Sources {
			var source Source
			if json.Unmarshal(declaration, &source) != nil || saved.Owners[source.ID] != entry.ID {
				continue
			}
			source.PluginID, source.Version = entry.ID, entry.Version
			source.Environment = len(entry.Env) != 0
			for _, tool := range entry.Contributes.Tools {
				if tool.Source == source.ID {
					source.Tools = append(source.Tools, tool)
				}
			}
			result = append(result, source)
		}
	}
	return result, nil
}

func (r *Registry) SourceCall(ctx context.Context, source Source, operation pluginv1.Operation, params any, host plugin.Host) (json.RawMessage, error) {
	switch operation {
	case pluginv1.Operation_OPERATION_NORMALIZE_SETTINGS, pluginv1.Operation_OPERATION_NORMALIZE_KEY,
		pluginv1.Operation_OPERATION_ENV_CREDENTIAL, pluginv1.Operation_OPERATION_LOGIN,
		pluginv1.Operation_OPERATION_LIST, pluginv1.Operation_OPERATION_FETCH,
		pluginv1.Operation_OPERATION_COMMENTS, pluginv1.Operation_OPERATION_IMAGE:
	case pluginv1.Operation_OPERATION_TOOL_SCOPES, pluginv1.Operation_OPERATION_TOOL_TARGET, pluginv1.Operation_OPERATION_CALL_TOOL:
		if len(source.Tools) == 0 {
			return nil, errors.New("来源插件未声明工具")
		}
	default:
		return nil, errors.New("无效的来源插件操作")
	}
	input, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	saved, err := r.read()
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	index, record, current := findPlugin(saved, source.PluginID)
	if index < 0 || !record.Enabled || current.Version != source.Version || saved.Owners[source.ID] != source.PluginID {
		r.mu.Unlock()
		return nil, &plugin.Problem{Code: "not-configured", Message: "来源插件已切换或停用"}
	}
	pkg, err := r.loadPackage(source.PluginID, source.Version, record)
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	if !slices.Contains(pkg.program.Identity.Sources, source.ID) {
		r.mu.Unlock()
		return nil, errors.New("插件未声明这个来源")
	}
	if operation == pluginv1.Operation_OPERATION_CALL_TOOL {
		var request struct{ Tool string }
		if json.Unmarshal(input, &request) != nil || !slices.Contains(pkg.program.Identity.Tools, source.ID+"_"+request.Tool) {
			r.mu.Unlock()
			return nil, errors.New("插件未声明这个工具")
		}
	}
	ctx, finish := r.trackOperation(ctx, source.PluginID, false)
	r.mu.Unlock()
	defer finish()
	return pkg.program.Run(ctx, operation, input, host)
}
