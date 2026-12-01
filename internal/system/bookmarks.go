package system

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/net/html"
	"helico/internal/protocol"
	"helico/internal/store"
)

const maxBookmarkFile = 64 << 20

var errBrowserProfileTooLarge = errors.New("browser profile file exceeds its size limit")

type BookmarkSource struct {
	ID      string `json:"id"`
	Browser string `json:"browser"`
	Profile string `json:"profile"`
	Count   int    `json:"count"`
}

type chromiumProfile struct {
	id, name, searchHomepage string
	darwin, windows, linux   string
}

var chromiumBrowsers = []chromiumProfile{
	{"chrome", "Google Chrome", "https://www.google.com/", "Google/Chrome", "Google/Chrome/User Data", "google-chrome"},
	{"edge", "Microsoft Edge", "https://www.bing.com/", "Microsoft Edge", "Microsoft/Edge/User Data", "microsoft-edge"},
	{"brave", "Brave", "https://search.brave.com/", "BraveSoftware/Brave-Browser", "BraveSoftware/Brave-Browser/User Data", "BraveSoftware/Brave-Browser"},
	{"arc", "Arc", "", "Arc/User Data", "", ""},
	{"vivaldi", "Vivaldi", "", "Vivaldi", "Vivaldi/User Data", "vivaldi"},
	{"chromium", "Chromium", "https://www.google.com/", "Chromium", "Chromium/User Data", "chromium"},
}

func (browser chromiumProfile) directory() string {
	var folder string
	switch runtime.GOOS {
	case "windows":
		if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) && browser.windows != "" {
			return filepath.Join(local, filepath.FromSlash(browser.windows))
		}
		return ""
	case "darwin":
		folder = browser.darwin
	case "linux":
		folder = browser.linux
	}
	config, err := os.UserConfigDir()
	if err != nil || folder == "" {
		return ""
	}
	return filepath.Join(config, filepath.FromSlash(folder))
}

func validChromiumProfile(profile string) bool {
	return filepath.IsLocal(profile) && profile != "." && !strings.ContainsAny(profile, "/\\\x00") && !strings.Contains(profile, "..")
}

func (f *Files) BookmarkSources(ctx context.Context) []BookmarkSource {
	found := []BookmarkSource{}
	if fileWindow(ctx) == nil {
		return found
	}
	for _, browser := range chromiumBrowsers {
		root, err := os.OpenRoot(browser.directory())
		if err != nil {
			continue
		}
		profiles := bookmarkProfiles(root)
		names := make([]string, 0, len(profiles))
		for name := range profiles {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, profile := range names {
			if ctx.Err() != nil {
				break
			}
			if !validChromiumProfile(profile) {
				continue
			}
			file, err := readBookmarkFile(root.Open, filepath.Join(profile, "Bookmarks"))
			if err != nil {
				continue
			}
			if count := len(parseChromiumBookmarks(file)); count != 0 {
				found = append(found, BookmarkSource{browser.id + "/" + profile, browser.name, profiles[profile], count})
			}
		}
		_ = root.Close()
	}
	return found
}

func bookmarkProfiles(root *os.Root) map[string]string {
	data, err := readBookmarkFile(root.Open, "Local State")
	var state struct {
		Profile struct {
			Cache map[string]json.RawMessage `json:"info_cache"`
		} `json:"profile"`
	}
	if err != nil || json.Unmarshal(data, &state) != nil || state.Profile.Cache == nil {
		return map[string]string{"Default": "Default"}
	}
	profiles := make(map[string]string, len(state.Profile.Cache))
	for id, raw := range state.Profile.Cache {
		var info struct{ Name string }
		if json.Unmarshal(raw, &info) != nil || info.Name == "" {
			info.Name = id
		}
		profiles[id] = info.Name
	}
	return profiles
}

func (f *Files) ReadBookmarks(ctx context.Context, id string) ([]store.BookmarkFields, error) {
	if fileWindow(ctx) != nil {
		name, profile, _ := strings.Cut(id, "/")
		for _, browser := range chromiumBrowsers {
			if browser.id != name || !validChromiumProfile(profile) {
				continue
			}
			root, err := os.OpenRoot(browser.directory())
			if err != nil {
				return nil, errors.New("bookmarks-unreadable")
			}
			defer root.Close()
			data, err := readBookmarkFile(root.Open, filepath.Join(profile, "Bookmarks"))
			if err == nil {
				return parseChromiumBookmarks(data), nil
			}
		}
	}
	return nil, errors.New("bookmarks-unreadable")
}

func (f *Files) PickBookmarksFile(ctx context.Context, locale string) ([]store.BookmarkFields, error) {
	window := fileWindow(ctx)
	if window == nil {
		return nil, nil
	}
	dialog := application.Get().Dialog.OpenFile().AttachToWindow(window).CanChooseFiles(true).CanChooseDirectories(false).
		SetTitle(fileLabel(locale, "Choose exported bookmarks", "选择导出的收藏文件")).
		AddFilter(fileLabel(locale, "Bookmarks page", "收藏网页文件"), "*.html;*.htm")
	chosen, err := selectedPath(dialog)
	if err != nil || chosen == nil {
		return nil, err
	}
	data, err := readBookmarkFile(os.Open, *chosen)
	if errors.Is(err, errBrowserProfileTooLarge) {
		return []store.BookmarkFields{}, nil
	}
	if err != nil {
		return nil, errors.New("bookmarks-unreadable")
	}
	return parseBookmarkHTML(string(data)), nil
}

func readBookmarkFile(open func(string) (*os.File, error), path string) ([]byte, error) {
	return readBrowserProfileFile(open, path, maxBookmarkFile)
}

func readBrowserProfileFile(open func(string) (*os.File, error), path string, limit int64) ([]byte, error) {
	file, err := open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid browser profile file")
	}
	if info.Size() > limit {
		return nil, errBrowserProfileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errBrowserProfileTooLarge
	}
	return data, err
}

func bookmarkPage(title, address, folder string) (store.BookmarkFields, bool) {
	address = strings.TrimSpace(address)
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" || parsed.Scheme != "http" && parsed.Scheme != "https" || len(address) > 4096 {
		return store.BookmarkFields{}, false
	}
	item := store.BookmarkFields{Title: protocol.ClipText(strings.TrimSpace(title), 500), URL: address}
	if folder = protocol.ClipText(strings.TrimSpace(folder), 500); folder != "" {
		item.Folder = &folder
	}
	return item, true
}

func parseChromiumBookmarks(data []byte) []store.BookmarkFields {
	found := []store.BookmarkFields{}
	var file struct{ Roots map[string]json.RawMessage }
	if json.Unmarshal(data, &file) != nil {
		return found
	}
	var walk func(json.RawMessage, string, int)
	walk = func(raw json.RawMessage, folder string, depth int) {
		if len(found) >= store.MaxBookmarks || depth >= 128 {
			return
		}
		var node struct {
			Type, URL string
			Name      json.RawMessage
			Children  []json.RawMessage
		}
		if json.Unmarshal(raw, &node) != nil {
			return
		}
		var name string
		_ = json.Unmarshal(node.Name, &name)
		switch node.Type {
		case "url":
			if page, ok := bookmarkPage(name, node.URL, folder); ok {
				found = append(found, page)
			}
		case "folder":
			if name != "" {
				if folder != "" {
					folder += " / "
				}
				folder = protocol.ClipText(folder+name, 500)
			}
			for _, child := range node.Children {
				walk(child, folder, depth+1)
			}
		}
	}
	roots := make([]string, 0, len(file.Roots))
	for name := range file.Roots {
		roots = append(roots, name)
	}
	slices.Sort(roots)
	for _, name := range roots {
		walk(file.Roots[name], "", 0)
	}
	return found
}

func parseBookmarkHTML(data string) []store.BookmarkFields {
	found := []store.BookmarkFields{}
	folders := []string{}
	tokens := html.NewTokenizer(strings.NewReader(data))
	var heading, address, element string
	var text strings.Builder
	for len(found) < store.MaxBookmarks {
		switch tokens.Next() {
		case html.ErrorToken:
			return found
		case html.TextToken:
			if element != "" {
				text.Write(tokens.Text())
			}
		case html.StartTagToken:
			switch token := tokens.Token(); token.Data {
			case "h3":
				element = "h3"
				text.Reset()
			case "a":
				element, address = "a", ""
				for _, attr := range token.Attr {
					if attr.Key == "href" {
						address = attr.Val
					}
				}
				text.Reset()
			case "dl":
				folder := ""
				if len(folders) != 0 {
					folder = folders[len(folders)-1]
				}
				if heading != "" {
					if folder != "" {
						folder += " / "
					}
					folder += heading
				}
				folders = append(folders, protocol.ClipText(folder, 500))
				heading = ""
			}
		case html.EndTagToken:
			switch name, _ := tokens.TagName(); string(name) {
			case "h3":
				if element == "h3" {
					heading, element = strings.TrimSpace(text.String()), ""
				}
			case "a":
				if element == "a" {
					folder := ""
					if len(folders) != 0 {
						folder = folders[len(folders)-1]
					}
					if page, ok := bookmarkPage(text.String(), address, folder); ok {
						found = append(found, page)
					}
					element = ""
				}
			case "dl":
				if len(folders) != 0 {
					folders = folders[:len(folders)-1]
				}
			}
		}
	}
	return found
}
