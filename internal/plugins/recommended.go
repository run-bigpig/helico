package plugins

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"helico/internal/protocol"
)

const BundledDirectory = "recommended-plugins"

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

func Recommendations() ([]Recommendation, error) {
	var entries []Recommendation
	err := json.Unmarshal(recommendationCatalog, &entries)
	repository := RecommendationRepository()
	for i := range entries {
		entries[i].Repository = repository
	}
	return entries, err
}

func RecommendationRepository() string {
	return protocol.ConfiguredGitHubRepository("HELICO_PLUGIN_REPOSITORY", protocol.PluginRepository)
}

func recommendation(id string) (Recommendation, bool) {
	entries, err := Recommendations()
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

func BundledPackage(root, id string) string {
	return filepath.Join(root, BundledDirectory, id+".zip")
}

func (r *Registry) HasBundledRecommendations() bool {
	entries, err := Recommendations()
	return r.bundledRoot != "" && err == nil && len(entries) > 0 && !slices.ContainsFunc(entries, func(entry Recommendation) bool {
		info, err := os.Lstat(BundledPackage(r.bundledRoot, entry.ID))
		return err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxPackageBytes
	})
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
	if r.bundledRoot != "" {
		info, err := r.install(ctx, Origin{Kind: "bundled"}, id, index >= 0)
		if !errors.Is(err, os.ErrNotExist) {
			return info, err
		}
	}
	if entry.Repository == "" {
		return Info{}, errors.New("未配置推荐插件的下载源")
	}
	return r.installRecommendedRelease(ctx, entry.origin(), id, index >= 0)
}

func (r *Registry) installRecommendedRelease(ctx context.Context, origin Origin, id string, update bool) (Info, error) {
	info, err := r.install(ctx, origin, id, update)
	entry, found := recommendation(id)
	if errors.Is(err, noNativeRelease) && found && origin == entry.origin() && origin.Repository == protocol.PluginReleaseRepository {
		origin.Repository = protocol.DefaultRepository
		return r.install(ctx, origin, id, update)
	}
	return info, err
}

func updateOrigin(record installed, id string) (Origin, error) {
	origin := record.Origin
	if origin.Kind == "local" {
		return origin, nil
	}
	entry, found := recommendation(id)
	if found && entry.Repository != "" {
		legacy := entry.Repository == protocol.PluginReleaseRepository && origin.Repository == protocol.DefaultRepository &&
			(origin.TagPrefix == "" || origin.TagPrefix == entry.TagPrefix)
		if origin.Kind == "bundled" || legacy || origin.Repository == entry.Repository && origin.TagPrefix == "" {
			return entry.origin(), nil
		}
	}
	if origin.Kind != "github" {
		return Origin{}, errors.New("无可用的插件更新源")
	}
	origin.Tag = ""
	return origin, nil
}
