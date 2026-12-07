package plugins

import (
	"archive/zip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
)

const (
	maxPackageFiles = 2048
	maxPackageBytes = 32 * 1024 * 1024
	maxManifestSize = 128 * 1024
)

var (
	pluginID        = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)
	contributionID  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	settingID       = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,31}$`)
	versionID       = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
	errLegacyPlugin = errors.New("此插件需要迁移到 Go 原生版本")
)

type manifest struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Engines struct {
		Helico string `json:"helico"`
	} `json:"engines"`
	Contributes struct {
		Sources []json.RawMessage `json:"sources"`
		Pages   []json.RawMessage `json:"pages"`
		Tools   []plugin.Tool     `json:"tools"`
	} `json:"contributes"`
	Entry struct {
		Runtime string `json:"runtime"`
		Main    string `json:"main"`
	} `json:"entry"`
	Env          []string                     `json:"env"`
	BrowserSites []protocol.PluginBrowserSite `json:"browserSites"`
}

type packagedPlugin struct {
	manifest  manifest
	raw       json.RawMessage
	program   Program
	integrity string
}

func packagePath(name string) (string, error) {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, `\:*?"<>|`+"\x00") {
		return "", errors.New("插件包包含不安全的路径")
	}
	for part := range strings.SplitSeq(name, "/") {
		if !filepath.IsLocal(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return "", errors.New("插件包包含不安全的文件名")
		}
	}
	return filepath.FromSlash(name), nil
}

func packageAsset(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mjs", ".js", ".cjs", ".json", ".md", ".txt", ".map", ".html", ".css", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	}
	return strings.EqualFold(filepath.Base(name), "LICENSE") || strings.EqualFold(filepath.Base(name), "NOTICE")
}

func readPackage(root, appVersion string) (packagedPlugin, error) {
	var candidate packagedPlugin
	manifestPath := filepath.Join(root, "manifest.json")
	info, err := os.Lstat(manifestPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxManifestSize {
		return candidate, errors.New("插件 manifest 无效或过大")
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil || len(raw) > maxManifestSize {
		return candidate, errors.New("插件 manifest 无法读取")
	}
	var parsed manifest
	if err := json.Unmarshal(raw, &parsed); err != nil || !pluginID.MatchString(parsed.ID) || len(parsed.ID) > 120 ||
		!versionID.MatchString(parsed.Version) || len(parsed.Version) > 80 {
		return candidate, errors.New("插件标识或版本无效")
	}
	if _, err := semver.StrictNewVersion(parsed.Version); err != nil {
		return candidate, errors.New("插件版本无效")
	}
	if parsed.Entry.Runtime == "node" {
		return candidate, errLegacyPlugin
	}
	if parsed.Entry.Runtime != "go" || len(parsed.Entry.Main) > 240 {
		return candidate, errors.New("插件入口必须是 Go 原生可执行文件")
	}
	version, versionErr := protocol.ParseAppVersion(appVersion)
	constraint, constraintErr := semver.NewConstraint(parsed.Engines.Helico)
	if versionErr != nil || constraintErr != nil || len(parsed.Engines.Helico) > 100 {
		return candidate, errors.New("插件引擎版本无效")
	}
	constraint.IncludePrerelease = true
	if !constraint.Check(version) {
		return candidate, errors.New("插件不兼容当前 helico 版本")
	}
	if len(parsed.Env) > 32 {
		return candidate, errors.New("插件声明了过多环境变量")
	}
	if _, err := environment(parsed.Env); err != nil {
		return candidate, err
	}
	sites := make(map[string]bool, len(parsed.BrowserSites))
	if len(parsed.BrowserSites) > 8 {
		return candidate, errors.New("插件声明了过多登录站点")
	}
	for _, site := range parsed.BrowserSites {
		if !site.Valid() || sites[site.ID] {
			return candidate, errors.New("插件登录站点无效或重复")
		}
		sites[site.ID] = true
	}
	if len(parsed.Contributes.Sources) > 16 || len(parsed.Contributes.Pages) > 4 || len(parsed.Contributes.Sources)+len(parsed.Contributes.Pages) == 0 {
		return candidate, errors.New("插件来源或页面声明无效")
	}
	entry, err := packagePath(parsed.Entry.Main)
	if err != nil {
		return candidate, err
	}
	binary := filepath.Join(root, entry)
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(binary), ".exe") {
		return candidate, errors.New("Windows 插件入口需要 .exe 扩展名")
	}
	if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() {
		return candidate, errors.New("找不到插件入口")
	}
	if err := validatePluginBinary(binary); err != nil {
		return candidate, err
	}
	identity, err := declarations(root, parsed)
	if err != nil {
		return candidate, err
	}
	integrity := sha256.New()
	var bytes int64
	var binarySum string
	if err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() || name != binary && !packageAsset(name) {
			return errors.New("插件包包含不支持的文件")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		bytes += info.Size()
		if bytes > maxPackageBytes {
			return errors.New("插件包过大")
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		sum, err := binaryDigest(name)
		if err != nil {
			return err
		}
		fmt.Fprintf(integrity, "%s\x00%s\n", filepath.ToSlash(relative), sum)
		if name == binary {
			binarySum = sum
		}
		return nil
	}); err != nil {
		return candidate, err
	}
	return packagedPlugin{manifest: parsed, raw: raw, integrity: hex.EncodeToString(integrity.Sum(nil)),
		program: Program{Executable: binary, Identity: identity, Env: parsed.Env, SHA256: binarySum}}, nil
}

func validatePluginBinary(binary string) error {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return errors.New("插件入口不是可识别的 Go 可执行文件")
	}
	var compiledOS, compiledArch string
	for _, entry := range info.Settings {
		switch entry.Key {
		case "GOOS":
			compiledOS = entry.Value
		case "GOARCH":
			compiledArch = entry.Value
		}
	}
	if compiledOS != runtime.GOOS || compiledArch != runtime.GOARCH {
		return fmt.Errorf("插件入口面向 %s/%s，当前系统是 %s/%s", compiledOS, compiledArch, runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

func declarations(root string, parsed manifest) (plugin.Identity, error) {
	identity := plugin.Identity{ID: parsed.ID, Version: parsed.Version}
	sources, pages := map[string]bool{}, map[string]bool{}
	for _, data := range parsed.Contributes.Sources {
		var source struct {
			ID, Name string
			Settings []struct {
				Key, Type, Label string
				Required         *bool
			}
			CommentSync  *int
			InboxFilters *protocol.SourceInboxFilters
		}
		if json.Unmarshal(data, &source) != nil || !contributionID.MatchString(source.ID) || sources[source.ID] ||
			source.Name == "" || len([]rune(source.Name)) > 64 || source.Settings == nil || len(source.Settings) > 32 ||
			source.CommentSync != nil && *source.CommentSync != 1 {
			return identity, errors.New("插件来源声明无效或重名")
		}
		if source.InboxFilters != nil && !source.InboxFilters.Valid() {
			return identity, errors.New("插件工作项筛选声明无效")
		}
		fields := map[string]bool{}
		for _, field := range source.Settings {
			if !settingID.MatchString(field.Key) || fields[field.Key] || field.Required == nil {
				return identity, errors.New("插件来源设置字段无效或重名")
			}
			switch field.Type {
			case "text", "url", "textarea", "select":
			default:
				return identity, errors.New("插件来源设置类型无效")
			}
			fields[field.Key] = true
		}
		sources[source.ID] = true
		identity.Sources = append(identity.Sources, source.ID)
	}
	tools, err := validateTools(parsed.Contributes.Tools, sources)
	if err != nil {
		return identity, err
	}
	identity.Tools = tools
	for _, data := range parsed.Contributes.Pages {
		var page struct{ ID, Label, Entry string }
		if json.Unmarshal(data, &page) != nil || !contributionID.MatchString(page.ID) || pages[page.ID] ||
			page.Label == "" || len([]rune(page.Label)) > 64 || len(page.Entry) > 240 {
			return identity, errors.New("插件页面声明无效或重名")
		}
		name, err := packagePath(page.Entry)
		folder := path.Dir(page.Entry)
		if err != nil || folder == "." || path.Ext(page.Entry) != ".html" || strings.HasPrefix(parsed.Entry.Main, folder+"/") {
			return identity, errors.New("插件页面入口必须在独立的 HTML 目录内")
		}
		if info, err := os.Lstat(filepath.Join(root, name)); err != nil || !info.Mode().IsRegular() {
			return identity, errors.New("找不到插件页面入口")
		}
		pages[page.ID] = true
		identity.Pages = append(identity.Pages, page.ID)
	}
	return identity, nil
}

type stagingFiles struct {
	root  string
	seen  map[string]bool
	bytes int64
}

func (s *stagingFiles) place(name string, dir bool, size int64, open func() (io.ReadCloser, error)) error {
	clean, err := packagePath(name)
	if err != nil {
		return err
	}
	key := strings.ToLower(name)
	if s.seen[key] || len(s.seen) >= maxPackageFiles || size < 0 || s.bytes+size > maxPackageBytes {
		return errors.New("插件包过大、文件过多或重名")
	}
	s.seen[key] = true
	destination := filepath.Join(s.root, clean)
	if dir {
		return os.MkdirAll(destination, 0700)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	file, err := open()
	if err != nil {
		return err
	}
	defer file.Close()
	target, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	read, err := io.Copy(target, io.LimitReader(file, size+1))
	if err = errors.Join(err, target.Close()); err != nil {
		return err
	}
	if read != size {
		return errors.New("读取时插件文件发生改变")
	}
	s.bytes += read
	return nil
}

func stagePackage(source, destination string) error {
	if !filepath.IsAbs(source) {
		return errors.New("插件路径需要是绝对路径")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	stage := stagingFiles{root: destination, seen: map[string]bool{}}
	if info.IsDir() {
		root, err := os.OpenRoot(source)
		if err != nil {
			return err
		}
		defer root.Close()
		return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || name == "." {
				return err
			}
			if !entry.Type().IsRegular() && !entry.IsDir() {
				return errors.New("插件包不允许链接或特殊文件")
			}
			if entry.IsDir() {
				return stage.place(name, true, 0, nil)
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return stage.place(name, false, info.Size(), func() (io.ReadCloser, error) { return root.Open(filepath.FromSlash(name)) })
		})
	}
	if !info.Mode().IsRegular() || info.Size() > maxPackageBytes {
		return errors.New("插件 ZIP 无效或过大")
	}
	archive, err := zip.OpenReader(source)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, member := range archive.File {
		dir := member.FileInfo().IsDir()
		if (!member.Mode().IsRegular() && !dir) || member.UncompressedSize64 > maxPackageBytes {
			return errors.New("插件 ZIP 文件过大或包含链接及特殊文件")
		}
		if err := stage.place(strings.TrimSuffix(member.Name, "/"), dir, int64(member.UncompressedSize64), member.Open); err != nil {
			return err
		}
	}
	return nil
}

func binaryDigest(binary string) (string, error) {
	file, err := os.Open(binary)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	return hex.EncodeToString(hash.Sum(nil)), err
}
