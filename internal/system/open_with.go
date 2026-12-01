package system

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type OpenWithApp struct {
	ID   string  `json:"id"`
	Name string  `json:"name"`
	Kind string  `json:"kind"`
	Icon *string `json:"icon"`
}

type installedOpenWithApp struct {
	OpenWithApp
	path string
}

var openWithCatalog = []struct {
	id, name, kind string
	bundles        []string
}{
	{"vscode", "VS Code", "editor", []string{"Visual Studio Code.app"}},
	{"cursor", "Cursor", "editor", []string{"Cursor.app"}},
	{"zed", "Zed", "editor", []string{"Zed.app"}},
	{"sublime", "Sublime Text", "editor", []string{"Sublime Text.app"}},
	{"idea", "IntelliJ IDEA", "editor", []string{"IntelliJ IDEA.app", "IntelliJ IDEA Ultimate.app", "IntelliJ IDEA CE.app", "IntelliJ IDEA Community Edition.app"}},
	{"webstorm", "WebStorm", "editor", []string{"WebStorm.app"}},
	{"pycharm", "PyCharm", "editor", []string{"PyCharm.app", "PyCharm Professional Edition.app", "PyCharm CE.app", "PyCharm Community Edition.app"}},
	{"goland", "GoLand", "editor", []string{"GoLand.app"}},
	{"xcode", "Xcode", "editor", []string{"Xcode.app"}},
	{"terminal", "终端", "terminal", []string{"Terminal.app"}},
	{"iterm", "iTerm2", "terminal", []string{"iTerm.app"}},
	{"warp", "Warp", "terminal", []string{"Warp.app"}},
	{"ghostty", "Ghostty", "terminal", []string{"Ghostty.app"}},
}

var installedOpenWithApps = sync.OnceValue(func() []installedOpenWithApp {
	if runtime.GOOS != "darwin" {
		return nil
	}
	folders := []string{"/Applications", "/Applications/Utilities", "/System/Applications/Utilities"}
	if home, err := os.UserHomeDir(); err == nil {
		folders = append(folders, filepath.Join(home, "Applications"), filepath.Join(home, "Applications", "JetBrains Toolbox"))
	}
	return findOpenWithApps(folders)
})

func findOpenWithApps(folders []string) []installedOpenWithApp {
	var installed []installedOpenWithApp
	for _, app := range openWithCatalog {
	search:
		for _, bundle := range app.bundles {
			for _, folder := range folders {
				location := filepath.Join(folder, bundle)
				if _, err := os.Stat(location); err == nil {
					installed = append(installed, installedOpenWithApp{
						OpenWithApp: OpenWithApp{ID: app.id, Name: app.name, Kind: app.kind},
						path:        location,
					})
					break search
				}
			}
		}
	}
	return installed
}

func (f *Files) OpenWithApps(ctx context.Context) []OpenWithApp {
	apps := []OpenWithApp{}
	if fileWindow(ctx) == nil {
		return apps
	}
	remote := !f.backend.Access().FilesHere
	for _, installed := range installedOpenWithApps() {
		if !remote || remoteEditor(installed.ID) {
			app := installed.OpenWithApp
			app.Icon = openWithIcon(installed.path)
			apps = append(apps, app)
		}
	}
	return apps
}

func (f *Files) OpenWith(ctx context.Context, name, id, locale string) string {
	invalid := fileLabel(locale, "Invalid file path", "文件路径无效")
	if fileWindow(ctx) == nil || strings.ContainsRune(name, 0) {
		return invalid
	}
	access := f.backend.Access()
	if !access.FilesHere {
		if !path.IsAbs(name) {
			return invalid
		}
		if access.Where == nil || !remoteEditor(id) {
			return fileLabel(locale, "This app cannot open files on the server", "这个应用打不开服务器上的文件")
		}
		target := remoteEditorURL(id, access.Where.Host, name, id != "zed" && f.backend.RemotePathIsFile(ctx, name))
		if openFile(target) == nil {
			return ""
		}
		return fileLabel(locale, "Cannot open on the server: ", "无法打开服务器上的：") + name
	}
	local := f.backend.FromBackendPath(name)
	if !filepath.IsAbs(local) {
		return invalid
	}
	for _, app := range installedOpenWithApps() {
		if app.ID != id {
			continue
		}
		if err := openInApp(ctx, app, local); err == nil {
			return ""
		}
		return fileLabel(locale, "Cannot open with "+app.Name+": ", "无法用 "+app.Name+" 打开：") + local
	}
	return fileLabel(locale, "App not found", "找不到这个应用")
}

func openInApp(ctx context.Context, app installedOpenWithApp, file string) error {
	if app.Kind == "terminal" {
		info, err := os.Stat(file)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			file = filepath.Dir(file)
		}
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", app.path, file).Run()
}

func remoteEditor(id string) bool {
	return id == "vscode" || id == "cursor" || id == "zed"
}

// Match encodeURIComponent for individual URL components. Keep separators and
// the editor's optional line and column suffix outside the escaped components.
func remoteEditorURL(id, destination, file string, isFile bool) string {
	escape := strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")
	component := func(value string) string { return escape.Replace(url.QueryEscape(value)) }
	parts := strings.Split(file, "/")
	for i, part := range parts {
		parts[i] = component(part)
	}
	encodedPath := strings.Join(parts, "/")
	if id == "zed" {
		address := strings.Split(destination, "@")
		for i, part := range address {
			address[i] = component(part)
		}
		return "zed://ssh/" + strings.Join(address, "@") + encodedPath
	}
	if isFile {
		encodedPath += ":1:1"
	}
	return id + "://vscode-remote/ssh-remote+" + component(destination) + encodedPath
}
