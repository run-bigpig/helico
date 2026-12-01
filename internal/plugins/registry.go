package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/Masterminds/semver/v3"

	"helico/internal/fileops"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type Origin struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitempty"`
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	TagPrefix  string `json:"tagPrefix,omitempty"`
	Asset      string `json:"asset,omitempty"`
}

var errOlderPluginVersion = errors.New("更新包版本早于当前版本")

type Info struct {
	ID       string            `json:"id"`
	Version  string            `json:"version"`
	Enabled  bool              `json:"enabled"`
	Sources  []json.RawMessage `json:"sources"`
	Pages    []json.RawMessage `json:"pages"`
	Versions []string          `json:"versions"`
	Origin   Origin            `json:"origin"`
	Problem  *string           `json:"problem"`
}

type installed struct {
	Manifest json.RawMessage   `json:"manifest"`
	Enabled  bool              `json:"enabled"`
	Versions []string          `json:"versions"`
	Origin   Origin            `json:"origin"`
	Hashes   map[string]string `json:"nativeHashes,omitempty"`
}

type state struct {
	Version int               `json:"version"`
	Plugins []json.RawMessage `json:"plugins"`
	Owners  map[string]string `json:"owners"`
}

const registryFilename = "active.json"

type Registry struct {
	root, appVersion string
	bundledRoot      string
	mu               sync.Mutex
	operations       map[string][]*operation
	releases         githubReleases
	settings         func(string) ([]map[string]string, error)
}

func NewRegistry(root, appVersion string) *Registry {
	r := &Registry{root: root, appVersion: appVersion, releases: newGitHubReleases()}
	if executable, err := os.Executable(); err == nil {
		r.bundledRoot = protocol.ResourceDirectory(filepath.Dir(executable))
	}
	return r
}

func (r *Registry) SetSettingsLookup(lookup func(string) ([]map[string]string, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settings = lookup
}

func (r *Registry) read() (state, error) {
	saved := state{Version: 1, Plugins: []json.RawMessage{}, Owners: map[string]string{"jira": "builtin", "github": DefaultPluginID}}
	body, err := os.ReadFile(filepath.Join(r.root, registryFilename))
	if errors.Is(err, os.ErrNotExist) {
		return saved, nil
	}
	if err != nil {
		return saved, err
	}
	if err := json.Unmarshal(body, &saved); err != nil || saved.Version != 1 || saved.Plugins == nil || saved.Owners == nil {
		return saved, errors.New("插件登记文件无效")
	}
	return saved, nil
}

func (r *Registry) save(next state) error {
	if err := os.MkdirAll(r.root, 0700); err != nil {
		return err
	}
	return privatejson.Write(filepath.Join(r.root, registryFilename), next)
}

func findPlugin(saved state, id string) (int, installed, manifest) {
	for i, raw := range saved.Plugins {
		var record installed
		var entry manifest
		if json.Unmarshal(raw, &record) == nil && json.Unmarshal(record.Manifest, &entry) == nil && entry.ID == id {
			return i, record, entry
		}
	}
	return -1, installed{}, manifest{}
}

func pluginInfo(record installed, entry manifest) Info {
	info := Info{ID: entry.ID, Version: entry.Version, Enabled: record.Enabled, Origin: record.Origin,
		Sources: entry.Contributes.Sources, Pages: entry.Contributes.Pages, Versions: slices.Clone(record.Versions)}
	if info.Sources == nil {
		info.Sources = []json.RawMessage{}
	}
	if info.Pages == nil {
		info.Pages = []json.RawMessage{}
	}
	if info.Versions == nil {
		info.Versions = []string{}
	}
	slices.SortFunc(info.Versions, func(a, b string) int {
		left, le := semver.StrictNewVersion(a)
		right, re := semver.StrictNewVersion(b)
		if le != nil || re != nil {
			return 0
		}
		return right.Compare(left)
	})
	if entry.Entry.Runtime != "go" || record.Hashes[entry.Version] == "" {
		problem := errLegacyPlugin.Error()
		info.Problem = &problem
	}
	return info
}

func (r *Registry) List() ([]Info, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return nil, err
	}
	results := make([]Info, 0, len(saved.Plugins))
	for _, raw := range saved.Plugins {
		var record installed
		var entry manifest
		if json.Unmarshal(raw, &record) == nil && json.Unmarshal(record.Manifest, &entry) == nil && pluginID.MatchString(entry.ID) && versionID.MatchString(entry.Version) {
			results = append(results, pluginInfo(record, entry))
		}
	}
	return results, nil
}

func (r *Registry) Install(ctx context.Context, origin Origin) (Info, error) {
	return r.install(ctx, origin, "", false)
}

func (r *Registry) GitHubPackages(ctx context.Context, repository string) (GitHubPackages, error) {
	return r.releases.packages(ctx, repository)
}

func (r *Registry) install(ctx context.Context, origin Origin, expectedID string, update bool) (Info, error) {
	if err := os.MkdirAll(r.root, 0700); err != nil {
		return Info{}, err
	}
	staging, err := os.MkdirTemp(r.root, ".install-*")
	if err != nil {
		return Info{}, err
	}
	defer os.RemoveAll(staging)
	switch origin.Kind {
	case "local":
		origin = Origin{Kind: "local", Path: origin.Path}
		err = stagePackage(origin.Path, staging)
	case "github":
		origin.Path = ""
		err = r.releases.stage(ctx, origin, staging)
	case "bundled":
		if _, found := recommendation(expectedID); !found || r.bundledRoot == "" {
			return Info{}, errors.New("请从推荐列表安装随附插件")
		}
		origin = Origin{Kind: "bundled"}
		err = stagePackage(BundledPackage(r.bundledRoot, expectedID), staging)
	default:
		err = errors.New("请选择本机的 Go 插件目录、ZIP 包或 GitHub 仓库")
	}
	if err != nil {
		return Info{}, err
	}
	pkg, err := readPackage(staging, r.appVersion)
	if err != nil {
		return Info{}, err
	}
	if err := os.Chmod(pkg.program.Executable, 0700); err != nil {
		return Info{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return Info{}, err
	}
	entry := pkg.manifest
	if expectedID != "" && entry.ID != expectedID {
		return Info{}, errors.New("更新包的插件 ID 不匹配")
	}
	index, record, previous := findPlugin(saved, entry.ID)
	if update && index < 0 {
		return Info{}, errors.New("未找到插件")
	}
	if update {
		current, currentErr := semver.StrictNewVersion(previous.Version)
		incoming, incomingErr := semver.StrictNewVersion(entry.Version)
		if currentErr != nil || incomingErr != nil || incoming.LessThan(current) {
			return Info{}, errOlderPluginVersion
		}
		if entry.Version == previous.Version && record.Hashes[entry.Version] == pkg.integrity {
			if origin != record.Origin {
				record.Origin = origin
				if err := r.commit(saved, index, record); err != nil {
					return Info{}, err
				}
			}
			return pluginInfo(record, previous), nil
		}
	}
	if slices.Contains(record.Versions, entry.Version) || previous.Version == entry.Version {
		return Info{}, errors.New("插件版本已安装，请选择回退版本")
	}
	for _, source := range pkg.program.Identity.Sources {
		owner := saved.Owners[source]
		if owner != "" && owner != entry.ID && !(source == "jira" && owner == "builtin" && entry.ID == "helico.jira") {
			return Info{}, fmt.Errorf("来源 %s 已被占用", source)
		}
		saved.Owners[source] = entry.ID
	}
	if index >= 0 {
		before := make([]string, 0, len(previous.Contributes.Sources))
		for _, raw := range previous.Contributes.Sources {
			var source struct{ ID string }
			if json.Unmarshal(raw, &source) != nil {
				return Info{}, errors.New("旧插件来源声明无效")
			}
			before = append(before, source.ID)
		}
		if !sameDeclarations(before, pkg.program.Identity.Sources) {
			return Info{}, errors.New("更新插件不能增删来源标识")
		}
	} else {
		record.Enabled = true
	}
	if err := r.verifyPackage(ctx, pkg); err != nil {
		return Info{}, err
	}
	directory := filepath.Join(r.root, entry.ID)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return Info{}, err
	}
	if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
		return Info{}, errors.New("插件目录无效")
	}
	destination := filepath.Join(directory, entry.Version)
	if err := os.RemoveAll(destination); err != nil {
		return Info{}, err
	}
	if err := fileops.Rename(ctx, staging, destination); err != nil {
		return Info{}, err
	}
	pkg.program.Executable = filepath.Join(destination, filepath.FromSlash(entry.Entry.Main))
	if err := pkg.program.Verify(ctx); err != nil {
		return Info{}, errors.Join(err, os.RemoveAll(destination))
	}
	record.Manifest, record.Origin = pkg.raw, origin
	record.Versions = append(record.Versions, entry.Version)
	if record.Hashes == nil {
		record.Hashes = map[string]string{}
	}
	record.Hashes[entry.Version] = pkg.integrity
	if err := r.commit(saved, index, record); err != nil {
		return Info{}, errors.Join(err, os.RemoveAll(destination))
	}
	r.cancelOperations(entry.ID)
	return pluginInfo(record, entry), nil
}

func (r *Registry) Update(ctx context.Context, id string) (Info, error) {
	r.mu.Lock()
	saved, err := r.read()
	r.mu.Unlock()
	if err != nil {
		return Info{}, err
	}
	index, record, active := findPlugin(saved, id)
	if index < 0 {
		return Info{}, errors.New("未找到插件")
	}
	origin, err := updateOrigin(record, id)
	if err != nil {
		return Info{}, err
	}
	var bundled Info
	if _, recommended := recommendation(id); recommended && r.bundledRoot != "" && origin.Kind == "github" &&
		(record.Origin.Kind == "bundled" || active.Entry.Runtime != "go" || record.Hashes[active.Version] == "") {
		bundled, err = r.install(ctx, Origin{Kind: "bundled"}, id, true)
		switch {
		case err == nil && bundled.Version != active.Version:
			return bundled, nil
		case err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errOlderPluginVersion):
			return Info{}, err
		}
	}
	info, err := r.installRecommendedRelease(ctx, origin, id, true)
	if bundled.ID != "" && (errors.Is(err, noNativeRelease) || errors.Is(err, errOlderPluginVersion)) {
		return bundled, nil
	}
	return info, err
}

func (r *Registry) commit(saved state, index int, record installed) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if index < 0 {
		saved.Plugins = append(saved.Plugins, raw)
	} else {
		saved.Plugins[index] = raw
	}
	return r.save(saved)
}

func (r *Registry) loadPackage(id, version string, record installed) (packagedPlugin, error) {
	checksum := record.Hashes[version]
	if !pluginID.MatchString(id) || !versionID.MatchString(version) || checksum == "" {
		return packagedPlugin{}, errLegacyPlugin
	}
	pkg, err := readPackage(filepath.Join(r.root, id, version), r.appVersion)
	if err != nil {
		return packagedPlugin{}, err
	}
	if pkg.manifest.ID != id || pkg.manifest.Version != version || pkg.integrity != checksum {
		return packagedPlugin{}, errors.New("已安装插件的标识或校验值发生改变")
	}
	return pkg, nil
}

func (r *Registry) SetEnabled(ctx context.Context, id string, enabled bool) (Info, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return Info{}, err
	}
	index, record, entry := findPlugin(saved, id)
	if index < 0 {
		return Info{}, errors.New("未找到插件")
	}
	if enabled {
		pkg, err := r.loadPackage(id, entry.Version, record)
		if err != nil {
			return Info{}, err
		}
		if err := r.verifyPackage(ctx, pkg); err != nil {
			return Info{}, err
		}
	}
	record.Enabled = enabled
	if err := r.commit(saved, index, record); err != nil {
		return Info{}, err
	}
	if !enabled {
		r.cancelOperations(id)
	}
	return pluginInfo(record, entry), nil
}

func (r *Registry) Rollback(ctx context.Context, id, version string) (Info, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return Info{}, err
	}
	index, record, _ := findPlugin(saved, id)
	if index < 0 || !slices.Contains(record.Versions, version) {
		return Info{}, errors.New("未保留这个插件版本")
	}
	pkg, err := r.loadPackage(id, version, record)
	if err != nil {
		return Info{}, err
	}
	if err := r.verifyPackage(ctx, pkg); err != nil {
		return Info{}, err
	}
	record.Manifest = pkg.raw
	if err := r.commit(saved, index, record); err != nil {
		return Info{}, err
	}
	r.cancelOperations(id)
	return pluginInfo(record, pkg.manifest), nil
}

func (r *Registry) Uninstall(id string) error {
	if !pluginID.MatchString(id) {
		return errors.New("无效插件标识")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	saved, err := r.read()
	if err != nil {
		return err
	}
	index, _, _ := findPlugin(saved, id)
	if index < 0 {
		return errors.New("未找到插件")
	}
	saved.Plugins = slices.Delete(saved.Plugins, index, index+1)
	if err := r.save(saved); err != nil {
		return err
	}
	r.cancelOperations(id)
	return os.RemoveAll(filepath.Join(r.root, id))
}
