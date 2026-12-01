package pets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/Masterminds/semver/v3"

	"helico/internal/fileops"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

// Repository is the default GitHub repository for community pet packs.
var Repository = "run-bigpig/helico-pets"

const builtinID = "helico-butterfly"

func retiredPet(id string) bool {
	switch id {
	case "clay", "moss", "zip", "helico-dusk":
		return true
	}
	return false
}

type Progress struct {
	ID       string `json:"id"`
	Received int    `json:"received"`
	Total    int    `json:"total"`
}

type State struct {
	Catalog   []catalogEntry `json:"catalog"`
	Installed []Metadata     `json:"installed"`
	Downloads []Progress     `json:"downloads"`
}

type Resource struct {
	Manifest manifest          `json:"manifest"`
	Assets   map[string][]byte `json:"assets"`
}

type download struct {
	progress Progress
	cancel   context.CancelFunc
	done     chan struct{}
	result   State
	err      error
}

type Library struct {
	ctx        context.Context
	cancel     context.CancelFunc
	root       *os.Root
	directory  string
	repository string
	http       *http.Client
	changed    func(State)

	mu         sync.Mutex
	work       sync.WaitGroup
	catalog    catalogFile
	installed  []Metadata
	downloads  []*download
	refreshing chan struct{}
}

func Open(ctx context.Context, folder, developmentDirectory string, client *http.Client, changed func(State)) (*Library, error) {
	if err := os.MkdirAll(folder, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithCancel(ctx)
	l := &Library{ctx: ctx, cancel: cancel, root: root, directory: developmentDirectory, http: client,
		repository: protocol.ConfiguredGitHubRepository("HELICO_PET_REPOSITORY", Repository),
		changed:    changed, catalog: catalogFile{Format: 1, Pets: []catalogEntry{}}, installed: []Metadata{}}
	l.load()
	return l, nil
}

func (l *Library) load() {
	if data, err := readFile(l.root, "catalog.json", maxCatalog); err == nil {
		if catalog, err := parseCatalog(data, l.repository, l.directory != ""); err == nil {
			l.catalog = catalog
		}
	}
	var installed []Metadata
	data, err := readFile(l.root, "installed.json", maxCatalog)
	if err != nil || json.Unmarshal(data, &installed) != nil || len(installed) > 100 {
		return
	}
	for _, item := range installed {
		if !item.valid() {
			return
		}
	}
	for _, item := range installed {
		if item.ID == builtinID || retiredPet(item.ID) {
			continue
		}
		m, err := l.manifest(item)
		if err == nil {
			l.installed = append(l.installed, m.Metadata)
		}
	}
}

func (l *Library) Close() {
	l.mu.Lock()
	l.cancel()
	l.mu.Unlock()
	l.work.Wait()
	_ = l.root.Close()
}

func (l *Library) state() State {
	state := State{
		Catalog:   make([]catalogEntry, 0, len(l.catalog.Pets)),
		Installed: slices.Clone(l.installed),
		Downloads: make([]Progress, 0, len(l.downloads)),
	}
	for _, entry := range l.catalog.Pets {
		if entry.ID != builtinID && !retiredPet(entry.ID) {
			state.Catalog = append(state.Catalog, entry)
		}
	}
	for _, op := range l.downloads {
		state.Downloads = append(state.Downloads, op.progress)
	}
	return state
}

func (l *Library) publish() {
	if l.changed != nil {
		l.changed(l.state())
	}
}

func (l *Library) List(refresh bool) State {
	if refresh {
		l.refresh()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state()
}

func (l *Library) Install(id string) (State, error) {
	l.mu.Lock()
	if l.ctx.Err() != nil {
		l.mu.Unlock()
		return State{}, reject("pets-unavailable")
	}
	if id == builtinID {
		l.mu.Unlock()
		return State{}, reject("pet-builtin")
	}
	if retiredPet(id) {
		l.mu.Unlock()
		return State{}, reject("pet-not-found")
	}
	if index := l.downloadIndex(id); index >= 0 {
		op := l.downloads[index]
		l.mu.Unlock()
		<-op.done
		return op.result, op.err
	}
	known := slices.IndexFunc(l.catalog.Pets, func(entry catalogEntry) bool { return entry.ID == id })
	current := slices.IndexFunc(l.installed, func(item Metadata) bool { return item.ID == id })
	if known < 0 && current < 0 {
		l.mu.Unlock()
		return State{}, reject("pet-not-found")
	}
	if known < 0 || current >= 0 && !older(l.installed[current].Version, l.catalog.Pets[known].Version) {
		state := l.state()
		l.mu.Unlock()
		return state, nil
	}
	entry := l.catalog.Pets[known]
	ctx, cancel := context.WithCancel(l.ctx)
	op := &download{progress: Progress{ID: id, Total: entry.Size}, cancel: cancel, done: make(chan struct{})}
	l.work.Add(1)
	l.downloads = append(l.downloads, op)
	l.publish()
	l.mu.Unlock()
	defer l.work.Done()
	defer cancel()

	err := l.install(ctx, entry, op)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			op.err = reject("pet-cancelled")
		} else {
			op.err = protocol.Reject("pet-download-failed", err.Error())
		}
	}
	index := l.downloadIndex(id)
	l.downloads = slices.Delete(l.downloads, index, index+1)
	l.publish()
	op.result = l.state()
	close(op.done)
	return op.result, op.err
}

func older(left, right string) bool {
	a, _ := semver.StrictNewVersion(left)
	b, _ := semver.StrictNewVersion(right)
	return a.LessThan(b)
}

func reject(reason string) error { return protocol.Reject(reason, reason) }

func (l *Library) downloadIndex(id string) int {
	return slices.IndexFunc(l.downloads, func(op *download) bool { return op.progress.ID == id })
}

func (l *Library) Cancel(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index := l.downloadIndex(id); index >= 0 {
		l.downloads[index].cancel()
	}
}

func (l *Library) Remove(id string) (State, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return State{}, reject("pets-unavailable")
	}
	if id == builtinID {
		return State{}, reject("pet-builtin")
	}
	if l.downloadIndex(id) >= 0 {
		return State{}, reject("pet-downloading")
	}
	next := slices.DeleteFunc(slices.Clone(l.installed), func(item Metadata) bool { return item.ID == id })
	if err := l.saveInstalled(next); err != nil {
		return State{}, err
	}
	if err := l.root.RemoveAll(id); err != nil {
		return State{}, err
	}
	return l.state(), nil
}

func (l *Library) saveInstalled(next []Metadata) error {
	if err := privatejson.Write(filepath.Join(l.root.Name(), "installed.json"), next); err != nil {
		return err
	}
	l.installed = next
	l.publish()
	return nil
}

func (l *Library) manifest(item Metadata) (manifest, error) {
	data, err := readFile(l.root, filepath.Join(item.ID, item.Version, "manifest.json"), maxManifest)
	if err != nil {
		return manifest{}, err
	}
	m, err := parseManifest(data)
	if err == nil && (m.ID != item.ID || m.Version != item.Version) {
		err = errors.New("pet package identity mismatch")
	}
	return m, err
}

func (l *Library) Read(id string) (Resource, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return Resource{}, reject("pets-unavailable")
	}
	index := slices.IndexFunc(l.installed, func(item Metadata) bool { return item.ID == id })
	if index < 0 {
		return Resource{}, reject("pet-not-installed")
	}
	item := l.installed[index]
	m, err := l.manifest(item)
	if err != nil {
		return Resource{}, protocol.Reject("pet-invalid", err.Error())
	}
	files := make(map[string][]byte, len(m.Assets))
	total := 0
	for name := range m.Assets {
		data, err := readFile(l.root, filepath.Join(item.ID, item.Version, name), maxAsset)
		if err != nil {
			return Resource{}, protocol.Reject("pet-invalid", err.Error())
		}
		total += len(data)
		if total > maxPackage {
			return Resource{}, protocol.Reject("pet-invalid", "pet images exceed the package size limit")
		}
		files[name] = data
	}
	if err := validateAssets(m, files); err != nil {
		return Resource{}, protocol.Reject("pet-invalid", err.Error())
	}
	return Resource{Manifest: m, Assets: files}, nil
}

func (l *Library) installPackage(ctx context.Context, m manifest, files map[string][]byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	next := slices.DeleteFunc(slices.Clone(l.installed), func(item Metadata) bool { return item.ID == m.ID })
	if len(next) >= 100 {
		return errors.New("too many installed pets")
	}
	staging, err := os.MkdirTemp(l.root.Name(), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(staging, name), data, 0600); err != nil {
			return err
		}
	}
	if err := l.root.Mkdir(m.ID, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if parent, err := l.root.Lstat(m.ID); err != nil || !parent.IsDir() {
		return fmt.Errorf("invalid pet directory %s", m.ID)
	}
	return l.commitPackage(ctx, staging, filepath.Join(m.ID, m.Version), append(next, m.Metadata))
}

func (l *Library) commitPackage(ctx context.Context, staging, destination string, next []Metadata) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The index still points to the old version until the new directory is complete.
	if err := l.root.RemoveAll(destination); err != nil {
		return err
	}
	if err := fileops.Rename(ctx, staging, filepath.Join(l.root.Name(), destination)); err != nil {
		return err
	}
	if err := l.saveInstalled(next); err != nil {
		return errors.Join(err, l.root.RemoveAll(destination))
	}
	return nil
}
