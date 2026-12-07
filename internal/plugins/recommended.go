package plugins

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"

	"helico/internal/protocol"
)

//go:embed recommended.json
var recommendationCatalog []byte

type Recommendation struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	DescriptionEn string `json:"descriptionEn"`
	Repository    string `json:"repository,omitempty"`
	TagPrefix     string `json:"tagPrefix,omitempty"`
	Asset         string `json:"asset,omitempty"`
}

func recommendations() ([]Recommendation, error) {
	var entries []Recommendation
	err := json.Unmarshal(recommendationCatalog, &entries)
	repository := protocol.ConfiguredGitHubRepository("HELICO_PLUGIN_REPOSITORY", protocol.PluginRepository)
	for i := range entries {
		entries[i].Repository = repository
	}
	return entries, err
}

func recommendation(id string) (Recommendation, bool) {
	entries, err := recommendations()
	if err == nil {
		for _, entry := range entries {
			if entry.ID == id {
				return entry, true
			}
		}
	}
	return Recommendation{}, false
}

func (entry Recommendation) origin() Origin {
	return Origin{Kind: "github", Repository: entry.Repository, TagPrefix: entry.TagPrefix, Asset: entry.Asset}
}

func (r *Registry) AvailableRecommendations() ([]Recommendation, error) {
	entries, err := recommendations()
	if err != nil {
		return nil, err
	}
	available := make([]Recommendation, 0, len(entries))
	for _, entry := range entries {
		if entry.Repository != "" {
			available = append(available, entry)
		}
	}
	return available, nil
}

func (r *Registry) InstallRecommended(ctx context.Context, id string) (Info, error) {
	entry, found := recommendation(id)
	if !found {
		return Info{}, errors.New("这个插件不在推荐列表中")
	}
	r.mu.Lock()
	saved, err := r.read()
	r.mu.Unlock()
	if err != nil {
		return Info{}, err
	}
	index, savedPlugin, active := findPlugin(saved, id)
	if index >= 0 && active.Entry.Runtime == "go" && savedPlugin.Hashes[active.Version] != "" {
		return pluginInfo(savedPlugin, active), nil
	}
	if entry.Repository == "" {
		return Info{}, errors.New("未配置推荐插件的下载源")
	}
	return r.install(ctx, entry.origin(), id, index >= 0)
}

func updateOrigin(record installed, id string) (Origin, error) {
	origin := record.Origin
	if origin.Kind == "local" {
		return origin, nil
	}
	entry, found := recommendation(id)
	if found && entry.Repository != "" {
		// Older installs record a bundled origin. Resolve their updates against the current catalog.
		if origin.Kind == "bundled" || origin.Repository == entry.Repository && origin.TagPrefix == "" {
			return entry.origin(), nil
		}
		if origin.Kind == "github" && origin.Repository == protocol.DefaultRepository && origin.TagPrefix == entry.TagPrefix {
			return entry.origin(), nil
		}
	}
	if origin.Kind != "github" {
		return Origin{}, errors.New("无可用的插件更新源")
	}
	origin.Tag = ""
	return origin, nil
}
