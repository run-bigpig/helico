package backend

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"helico/internal/browser"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/remotebundle"
)

type Location struct {
	Kind   string `json:"kind"`
	Distro string `json:"distro,omitempty"`
	Host   string `json:"host,omitempty"`
}

type LocationProblem struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Distro string `json:"distro,omitempty"`
	OS     string `json:"os,omitempty"`
	Arch   string `json:"arch,omitempty"`
}

type LocationState struct {
	WSL          bool             `json:"wsl"`
	SSH          bool             `json:"ssh"`
	Chosen       Location         `json:"chosen"`
	Running      string           `json:"running"`
	Distros      []WSLDistro      `json:"distros"`
	Problem      *LocationProblem `json:"problem"`
	NewerBackend *string          `json:"newerBackend"`
}

type LocationAccess struct {
	Where     *Location `json:"where"`
	FilesHere bool      `json:"filesHere"`
}

type DesktopBackend struct {
	local        *Launcher
	lifetime     context.Context
	stop         context.CancelFunc
	decide       sync.Once
	remoteMu     sync.Mutex
	changeMu     sync.Mutex
	remote       *remoteBackend
	chosen       Location
	problem      *LocationProblem
	bundles      string
	nativeBundle string
	configFile   string
}

func NewDesktopBackend(home string, activateInstalled bool) *DesktopBackend {
	ctx, cancel := context.WithCancel(context.Background())
	local := NewLauncher(home)
	local.activateInstalled = activateInstalled
	bundles := os.Getenv("HELICO_LINUX_BACKEND")
	var nativeBundle string
	if bundles == "" {
		if executable, err := os.Executable(); err == nil {
			resources := protocol.ResourceDirectory(filepath.Dir(executable))
			bundles = filepath.Join(resources, "remote")
			if runtime.GOOS == "linux" {
				nativeBundle = resources
			}
		}
	}
	return &DesktopBackend{
		local: local, lifetime: ctx, stop: cancel, bundles: bundles, nativeBundle: nativeBundle, configFile: filepath.Join(home, "backend.json"),
	}
}

func validLocation(location Location) bool {
	switch location.Kind {
	case "local":
		return true
	case "wsl":
		return location.Distro != "" && len([]rune(location.Distro)) <= 200 && strings.IndexFunc(location.Distro, unicode.IsControl) < 0
	case "ssh":
		return location.Host != "" && len([]rune(location.Host)) <= 255 && !strings.HasPrefix(location.Host, "-") &&
			strings.IndexFunc(location.Host, func(char rune) bool { return unicode.IsSpace(char) || unicode.IsControl(char) }) < 0
	default:
		return false
	}
}

func (b *DesktopBackend) available() (wsl, ssh bool) {
	hasBundle := b.hasBundle("amd64") || b.hasBundle("arm64")
	if runtime.GOOS == "windows" && hasBundle {
		_, err := exec.LookPath(windowsSystemCommand("wsl.exe"))
		wsl = err == nil
	}
	return wsl, hasBundle && sshAvailable()
}

// Linux desktop packages use their installed companions when deploying to the same CPU.
func (b *DesktopBackend) bundleSource(arch string) string {
	dir := filepath.Join(b.bundles, "linux-"+arch)
	if b.nativeBundle != "" && arch == runtime.GOARCH && !remotebundle.Available(dir) {
		return b.nativeBundle
	}
	return dir
}

func (b *DesktopBackend) hasBundle(arch string) bool {
	if b.bundles == "" {
		return false
	}
	return remotebundle.Available(b.bundleSource(arch))
}

func (b *DesktopBackend) initialize() {
	b.decide.Do(func() {
		var chosen Location
		stored, err := os.ReadFile(b.configFile)
		if err != nil || json.Unmarshal(stored, &chosen) != nil || !validLocation(chosen) {
			chosen = Location{Kind: "local"}
		}
		b.chosen = chosen
		if chosen.Kind == "local" {
			return
		}
		wsl, ssh := b.available()
		if chosen.Kind == "wsl" && !wsl {
			b.problem = &LocationProblem{Kind: "wsl-unavailable"}
			return
		}
		if chosen.Kind == "ssh" && !ssh {
			b.problem = &LocationProblem{Kind: "ssh-unavailable"}
			return
		}
		r := &remoteBackend{location: chosen, sshConfig: os.Getenv("HELICO_SSH_CONFIG")}
		b.problem = r.prepare(b.lifetime, b.bundleSource, os.Getenv("HELICO_REMOTE_HOME"))
		if b.problem == nil {
			ctx, cancel := context.WithTimeout(b.lifetime, 25*time.Second)
			defer cancel()
			if _, err := r.connect(ctx, b.lifetime); err != nil {
				b.problem = remoteFailure("start", err)
			}
		}
		if b.problem != nil {
			log.Printf("Go %s backend: %s %s", chosen.Kind, b.problem.Kind, b.problem.Detail)
			r.close()
			return
		}
		b.remote = r
	})
}

func (b *DesktopBackend) Endpoint(ctx context.Context) (protocol.CoreEndpoint, error) {
	b.initialize()
	if b.remote == nil {
		return b.local.Endpoint(ctx)
	}
	b.remoteMu.Lock()
	defer b.remoteMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return b.remote.connect(ctx, b.lifetime)
}

func (b *DesktopBackend) BrowserHostFile() string {
	b.initialize()
	if b.remote != nil {
		return filepath.Join(b.local.home, "browser", "desktop-host.json")
	}
	return browser.HostFile(b.local.home)
}

func (b *DesktopBackend) AttachBrowserHost(endpoint browser.HostEndpoint) {
	b.initialize()
	b.remoteMu.Lock()
	defer b.remoteMu.Unlock()
	if b.remote != nil && b.remote.browserHost != endpoint {
		b.remote.close()
		b.remote.browserHost = endpoint
	}
}

func (b *DesktopBackend) Access() LocationAccess {
	b.initialize()
	if b.remote == nil {
		return LocationAccess{FilesHere: true}
	}
	return LocationAccess{Where: &b.remote.location, FilesHere: b.remote.location.Kind == "wsl"}
}

func (b *DesktopBackend) State(ctx context.Context) LocationState {
	b.initialize()
	wsl, ssh := b.available()
	state := LocationState{WSL: wsl, SSH: ssh, Chosen: b.chosen, Running: "local", Distros: []WSLDistro{}, Problem: b.problem}
	if b.remote != nil {
		state.Running = b.remote.location.Kind
	}
	if wsl {
		state.Distros, _ = ListWSLDistros(ctx)
	}
	return state
}

func (b *DesktopBackend) ToBackendPath(local string) string {
	b.initialize()
	if b.remote == nil {
		return local
	}
	if b.remote.location.Kind == "wsl" {
		return LinuxPathForWSL(b.remote.location.Distro, local)
	}
	return ""
}

func (b *DesktopBackend) FromBackendPath(remote string) string {
	b.initialize()
	if b.remote == nil {
		return remote
	}
	if b.remote.location.Kind == "wsl" {
		if remote == "~" || strings.HasPrefix(remote, "~/") {
			remote = b.remote.shellHome + strings.TrimPrefix(remote, "~")
		}
		return WindowsPathForWSL(b.remote.location.Distro, remote)
	}
	return ""
}

func (b *DesktopBackend) DialogStart() string {
	b.initialize()
	if b.remote != nil && b.remote.location.Kind == "wsl" {
		return WindowsPathForWSL(b.remote.location.Distro, b.remote.shellHome)
	}
	return ""
}

// ChangeLocation saves the next launch's setting and starts the replacement desktop.
func (b *DesktopBackend) ChangeLocation(location Location) (bool, error) {
	if !validLocation(location) {
		return false, errors.New("invalid backend location")
	}
	b.changeMu.Lock()
	defer b.changeMu.Unlock()
	b.initialize()
	if location == b.chosen {
		return false, nil
	}
	wsl, ssh := b.available()
	if location.Kind == "wsl" && !wsl || location.Kind == "ssh" && !ssh {
		return false, errors.New("the selected backend is unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		return false, err
	}
	if err = os.MkdirAll(filepath.Dir(b.configFile), 0700); err != nil {
		return false, err
	}
	if err = privatejson.Write(b.configFile, location); err != nil {
		return false, err
	}
	command := exec.Command(executable, os.Args[1:]...)
	detach(command)
	if err := command.Start(); err != nil {
		return false, errors.Join(err, privatejson.Write(b.configFile, b.chosen))
	}
	_ = command.Process.Release()
	return true, nil
}

func (b *DesktopBackend) Close() {
	b.stop()
	b.decide.Do(func() {})
	b.remoteMu.Lock()
	defer b.remoteMu.Unlock()
	if b.remote != nil {
		b.remote.close()
	}
}
