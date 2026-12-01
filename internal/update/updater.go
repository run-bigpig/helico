package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type Preferences struct {
	Automatic  bool    `json:"automatic"`
	Prerelease bool    `json:"prerelease"`
	Skipped    *string `json:"skipped"`
}

type Latest struct {
	Version  string  `json:"version"`
	Notes    string  `json:"notes"`
	Page     string  `json:"page"`
	Download *string `json:"download"`
}

type State struct {
	Preferences
	Current    string        `json:"current"`
	Status     string        `json:"status"`
	Latest     *Latest       `json:"latest"`
	CanInstall bool          `json:"canInstall"`
	Progress   *float64      `json:"progress"`
	Error      *string       `json:"error"`
	Blockers   []interface{} `json:"blockers"`
	CheckedAt  *int64        `json:"checkedAt"`
}

type Options struct {
	Version    string
	Home       string
	API        string
	Repository string
	AppImage   bool
	Install    func(context.Context, string, string) error
	Publish    func(State)
}

type Updater struct {
	api       string
	loopback  bool
	client    *http.Client
	current   *semver.Version
	options   Options
	prefs     string
	downloads string
	operation sync.Mutex
	mu        sync.Mutex
	state     State
	selected  *release
	verified  string
}

func New(options Options) (*Updater, error) {
	if !protocol.ValidGitHubRepository(options.Repository) {
		return nil, errors.New("invalid update repository")
	}
	current, err := releaseVersion(options.Version)
	if err != nil {
		return nil, err
	}
	u := &Updater{
		current: current, options: options, prefs: filepath.Join(options.Home, "update.json"),
		downloads: filepath.Join(options.Home, "updates"),
		state:     State{Preferences: Preferences{Automatic: true}, Current: options.Version, Status: "idle", Blockers: []interface{}{}},
	}
	u.api = "https://api.github.com"
	if options.API != "" {
		u.api = strings.TrimRight(options.API, "/")
		if parsed, err := url.Parse(u.api); err == nil {
			u.loopback = isLoopback(parsed.Hostname())
		}
		if !u.allowsURL(u.api) {
			return nil, errors.New("invalid update API")
		}
	}
	u.client = &http.Client{
		CheckRedirect: func(request *http.Request, redirects []*http.Request) error {
			if !u.allowsURL(request.URL.String()) || len(redirects) > 10 {
				return errors.New("invalid update redirect")
			}
			return nil
		},
	}
	if data, err := os.ReadFile(u.prefs); err == nil {
		_ = json.Unmarshal(data, &u.state.Preferences)
	}
	return u, nil
}

func (u *Updater) State() State {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.state
}

func (u *Updater) change(edit func(*State)) {
	u.mu.Lock()
	edit(&u.state)
	state := u.state
	u.mu.Unlock()
	if u.options.Publish != nil {
		u.options.Publish(state)
	}
}

func (u *Updater) Save(automatic, prerelease *bool, skipped **string) error {
	u.mu.Lock()
	value := u.state.Preferences
	if automatic != nil {
		value.Automatic = *automatic
	}
	if prerelease != nil {
		value.Prerelease = *prerelease
	}
	if skipped != nil {
		value.Skipped = *skipped
	}
	err := os.MkdirAll(filepath.Dir(u.prefs), 0700)
	if err == nil {
		err = privatejson.Write(u.prefs, value)
	}
	if err == nil {
		u.state.Preferences = value
	}
	state := u.state
	u.mu.Unlock()
	if err == nil && u.options.Publish != nil {
		u.options.Publish(state)
	}
	return err
}

func (u *Updater) Run(ctx context.Context) {
	u.operation.Lock()
	u.restorePending()
	u.operation.Unlock()
	if state := u.State(); state.Status == "ready" && state.Automatic && state.Latest != nil &&
		(state.Skipped == nil || *state.Skipped != state.Latest.Version) {
		if u.Install(ctx) == nil && u.State().Status == "installing" {
			return
		}
	}
	first := time.NewTimer(10 * time.Second)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
		u.Check(ctx)
	}
	check := time.NewTicker(6 * time.Hour)
	defer check.Stop()
	retry := time.NewTicker(10 * time.Minute)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			u.Check(ctx)
		case <-retry.C:
			if state := u.State(); state.Status == "error" || state.Status == "available" {
				u.Check(ctx)
			}
		}
	}
}

func (u *Updater) Check(ctx context.Context) {
	if !u.operation.TryLock() {
		return
	}
	defer u.operation.Unlock()
	u.check(ctx)
}

func (u *Updater) SetPrerelease(ctx context.Context, enabled bool) error {
	if err := u.Save(nil, &enabled, nil); err != nil {
		return err
	}
	// A change made during a check or download must still refresh the offer.
	u.operation.Lock()
	defer u.operation.Unlock()
	u.check(ctx)
	return nil
}

func (u *Updater) check(ctx context.Context) {
	if ctx.Err() != nil || u.State().Status == "installing" {
		return
	}

	u.change(func(state *State) {
		if !state.Prerelease && u.selected != nil && u.selected.isPrerelease() {
			u.selected, u.verified = nil, ""
			state.Latest, state.CanInstall = nil, false
		}
		state.Status, state.Error = "checking", nil
	})
	request, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	releases, err := u.fetchReleases(request, u.State().Prerelease)
	at := time.Now().UnixMilli()
	if err != nil {
		u.change(func(state *State) {
			message := err.Error()
			state.Error, state.CheckedAt = &message, &at
			switch {
			case state.Latest == nil:
				state.Status = "error"
			case u.verified != "":
				state.Status = "ready"
			default:
				state.Status = "available"
			}
		})
		return
	}
	u.selected = chooseRelease(releases, u.current, u.State().Prerelease)
	u.offer(u.selected)
	u.change(func(state *State) { state.CheckedAt = &at })
	state := u.State()
	if u.canInstallSelected(state) && state.Automatic && state.Status != "ready" && (state.Skipped == nil || *state.Skipped != state.Latest.Version) {
		if err := u.download(ctx, *u.selected, *u.currentInstaller()); err != nil {
			u.fail(err)
		}
	}
}

func (u *Updater) offer(candidate *release) {
	u.verified = ""
	if candidate == nil {
		u.change(func(state *State) { state.Status, state.Latest, state.CanInstall = "none", nil, false })
		return
	}
	version := strings.TrimPrefix(candidate.Tag, "v")
	notes := []rune(candidate.Notes)
	display := Latest{Version: version, Notes: string(notes[:min(20000, len(notes))]), Page: candidate.Page}
	if !u.allowsURL(display.Page) {
		display.Page = "https://github.com/" + u.options.Repository + "/releases"
	}
	canInstall := false
	status := "available"
	if asset := u.currentInstaller(); asset != nil && u.allowsURL(asset.URL) {
		display.Download = &asset.URL
		_, signed := checksum(asset.Digest)
		canInstall = signed && u.options.Install != nil
		if canInstall && verifyDownload(u.downloadPath(*asset), *asset) == nil {
			u.verified = u.downloadPath(*asset)
			status = "ready"
		}
	}
	u.change(func(state *State) { state.Status, state.Latest, state.CanInstall = status, &display, canInstall })
}

func (u *Updater) currentInstaller() *asset {
	if u.selected == nil {
		return nil
	}
	return installer(*u.selected, runtime.GOOS, runtime.GOARCH, u.options.AppImage)
}

func (u *Updater) restorePending() {
	if u.State().Status != "idle" {
		return
	}
	data, err := os.ReadFile(filepath.Join(u.downloads, "pending.json"))
	var pending release
	if err != nil || json.Unmarshal(data, &pending) != nil {
		return
	}
	u.selected = chooseRelease([]release{pending}, u.current, u.State().Prerelease)
	if u.selected != nil {
		u.offer(u.selected)
	}
}

func (u *Updater) Install(ctx context.Context) error {
	if !u.operation.TryLock() {
		return nil
	}
	defer u.operation.Unlock()
	if !u.canInstallSelected(u.State()) {
		return nil
	}
	asset := u.currentInstaller()
	if asset == nil {
		return nil
	}
	path := u.downloadPath(*asset)
	if err := verifyDownload(path, *asset); err != nil {
		if err := u.download(ctx, *u.selected, *asset); err != nil {
			u.fail(err)
			return err
		}
	}
	var installing bool
	u.change(func(state *State) {
		if u.canInstallSelected(*state) {
			state.Status, state.Progress, state.Error = "installing", nil, nil
			installing = true
		}
	})
	if !installing {
		return nil
	}
	if err := u.options.Install(ctx, path, strings.TrimPrefix(u.selected.Tag, "v")); err != nil {
		u.fail(err)
		return err
	}
	return nil
}

func (u *Updater) canInstallSelected(state State) bool {
	return state.CanInstall && state.Status != "installing" && u.selected != nil &&
		(state.Prerelease || !u.selected.isPrerelease())
}

func (u *Updater) fail(err error) {
	u.change(func(state *State) {
		message := err.Error()
		state.Status, state.Progress, state.Error = "error", nil, &message
	})
}
