package pets

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf16"
)

const (
	IDPattern   = `^[a-z][a-z0-9-]*$`
	IDMaxLength = 64
	maxCatalog  = 1 << 20
	maxPackage  = 4 << 20
	maxAsset    = 2 << 20
	maxManifest = 64 << 10
)

var (
	idPattern      = regexp.MustCompile(IDPattern)
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	digestPattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	colorPattern   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	clipPattern    = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9\s.,+\-]+$`)
)

func ValidID(id string) bool { return len(id) <= IDMaxLength && idPattern.MatchString(id) }

type localized struct {
	Zh string `json:"zh"`
	En string `json:"en"`
}

func (value localized) valid() bool {
	for _, text := range []string{value.Zh, value.En} {
		if text == "" || len(utf16.Encode([]rune(text))) > 160 {
			return false
		}
	}
	return true
}

type Metadata struct {
	ID          string    `json:"id"`
	Version     string    `json:"version"`
	Name        localized `json:"name"`
	Description localized `json:"description"`
}

func (m Metadata) valid() bool {
	return ValidID(m.ID) && versionPattern.MatchString(m.Version) && m.Name.valid() && m.Description.valid()
}

type catalogEntry struct {
	Metadata
	Size    int    `json:"size"`
	SHA256  string `json:"sha256"`
	URL     string `json:"url"`
	Preview string `json:"preview"`
}

type catalogFile struct {
	Format int            `json:"format"`
	Pets   []catalogEntry `json:"pets"`
}

func packageURL(raw, repository string) bool {
	u, err := url.Parse(raw)
	return repository != "" && err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.User == nil &&
		strings.HasPrefix(path.Clean(u.Path), "/"+repository+"/releases/download/")
}

func parseCatalog(data []byte, repository string, local bool) (catalogFile, error) {
	var catalog catalogFile
	if err := json.Unmarshal(data, &catalog); err != nil || catalog.Format != 1 || catalog.Pets == nil || len(catalog.Pets) > 100 {
		return catalogFile{}, errors.New("invalid pet catalog")
	}
	seen := make(map[string]bool, len(catalog.Pets))
	for _, entry := range catalog.Pets {
		if !entry.Metadata.valid() || entry.Size < 1 || entry.Size > maxPackage || !digestPattern.MatchString(entry.SHA256) ||
			!local && !packageURL(entry.URL, repository) || seen[entry.ID] || !validPreview(entry.Preview) {
			return catalogFile{}, errors.New("invalid pet catalog entry")
		}
		seen[entry.ID] = true
	}
	return catalog, nil
}

func validPreview(preview string) bool {
	prefix, encoded, ok := strings.Cut(preview, ",")
	if !ok || len(preview) > 48000 || strings.ContainsAny(encoded, "\r\n") ||
		(prefix != "data:image/png;base64" && prefix != "data:image/webp;base64") {
		return false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	width, height := previewSize(prefix, data)
	return width >= 1 && width <= 512 && height >= 1 && height <= 512
}

type asset struct {
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Metadata
	Format int              `json:"format"`
	Rig    rig              `json:"rig"`
	Assets map[string]asset `json:"assets"`
}

func parseManifest(data []byte) (manifest, error) {
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil || m.Format != 1 || !m.Metadata.valid() || !m.Rig.valid() {
		return manifest{}, errors.New("invalid pet manifest")
	}
	assets := make(map[string]asset)
	for _, name := range assetNames(m.Rig.Typing != nil) {
		entry, exists := m.Assets[name]
		if !exists || entry.Size < 1 || entry.Size > maxAsset || !digestPattern.MatchString(entry.SHA256) {
			return manifest{}, errors.New("invalid pet asset declaration")
		}
		assets[name] = entry
	}
	if m.Rig.Typing == nil {
		for _, name := range typingAssets {
			if _, exists := m.Assets[name]; exists {
				return manifest{}, errors.New("pet typing assets require a typing rig")
			}
		}
	}
	m.Assets = assets
	return m, nil
}
