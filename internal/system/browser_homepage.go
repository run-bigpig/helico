package system

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
	"helico/internal/protocol"
)

const maxBrowserPreferences = 32 << 20

func (f *Files) BrowserHomepage(ctx context.Context) *string {
	if fileWindow(ctx) == nil {
		return nil
	}
	browser := defaultBrowserID()
	var homepage string
	switch browser {
	case "safari":
		home, _ := os.UserHomeDir()
		homepage = safariHomepage(ctx, home)
	case "firefox":
		homepage = firefoxHomepage(firefoxProfileDirectory())
	case "":
		return nil
	default:
		for _, profile := range chromiumBrowsers {
			if profile.id == browser {
				homepage = chromiumHomepage(profile.directory(), profile.searchHomepage)
				break
			}
		}
	}
	if homepage == "" {
		return nil
	}
	return &homepage
}

func browserApplicationID(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, suffix := range []string{".desktop", ".app", ".exe"} {
		name = strings.TrimSuffix(name, suffix)
	}
	name = strings.Map(func(character rune) rune {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' {
			return character
		}
		return -1
	}, name)
	switch name {
	case "googlechrome", "googlechromestable", "comgooglechrome", "chrome":
		return "chrome"
	case "microsoftedge", "microsoftedgestable", "commicrosoftedgemac", "msedge":
		return "edge"
	case "brave", "bravebrowser", "bravebrowserstable", "combravebrowser", "combravesoftwarebrowser":
		return "brave"
	case "arc", "companythebrowserbrowser":
		return "arc"
	case "vivaldi", "vivaldistable", "comvivaldivivaldi":
		return "vivaldi"
	case "chromium", "chromiumbrowser", "orgchromiumchromium":
		return "chromium"
	case "firefox", "mozillafirefox", "orgmozillafirefox":
		return "firefox"
	case "safari", "comapplesafari":
		return "safari"
	default:
		return ""
	}
}

func homepageURL(address string) string {
	if protocol.ClipText(address, 4096) != address || strings.ContainsAny(address, "{}") {
		return ""
	}
	address = strings.TrimSpace(address)
	if address == "about:blank" {
		return address
	}
	target, err := url.Parse(address)
	if err != nil || target.User != nil || target.Hostname() == "" || target.Scheme != "https" && target.Scheme != "http" {
		return ""
	}
	host := strings.ToLower(target.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	} else if host, err = idna.Lookup.ToASCII(host); err != nil {
		return ""
	}
	if port := target.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		if !(target.Scheme == "https" && number == 443 || target.Scheme == "http" && number == 80) {
			host += ":" + strconv.FormatUint(number, 10)
		}
	}
	target.Host = host
	if target.Path == "" {
		target.Path = "/"
	}
	// Keep the query's existing encoding and escape characters a browser URL would encode.
	var query strings.Builder
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(target.RawQuery); i++ {
		character := target.RawQuery[i]
		if character <= ' ' || character >= 127 || strings.ContainsRune(`"'<>#`, rune(character)) {
			query.WriteByte('%')
			query.WriteByte(hex[character>>4])
			query.WriteByte(hex[character&15])
		} else {
			query.WriteByte(character)
		}
	}
	target.RawQuery = query.String()
	address = target.String()
	if len(address) > 4096 {
		return ""
	}
	return address
}

// An omitted preference is allowed, while an explicit JSON null invalidates the file.
type browserPreference[T any] struct{ value *T }

func (p *browserPreference[T]) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.value); err != nil {
		return err
	}
	if p.value == nil {
		return errors.New("null browser preference")
	}
	return nil
}

func (p browserPreference[T]) orZero() T {
	if p.value != nil {
		return *p.value
	}
	var zero T
	return zero
}

type chromiumSearchEngine struct {
	NewTabURL browserPreference[string] `json:"new_tab_url"`
	URL       browserPreference[string] `json:"url"`
}

type chromiumSearchProvider struct {
	Engine browserPreference[chromiumSearchEngine] `json:"template_url_data"`
}

type chromiumHomepagePrefs struct {
	Homepage browserPreference[string]                 `json:"homepage"`
	IsNewTab browserPreference[bool]                   `json:"homepage_is_newtabpage"`
	Override browserPreference[string]                 `json:"newtab_page_location_override"`
	Search   browserPreference[chromiumSearchProvider] `json:"default_search_provider_data"`
}

func chromiumHomepage(directory, fallback string) string {
	if directory == "" {
		return ""
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return ""
	}
	defer root.Close()
	profile := "Default"
	var state struct {
		Profile struct {
			LastUsed *string `json:"last_used"`
		} `json:"profile"`
	}
	if data, err := readBrowserProfileFile(root.Open, "Local State", maxBrowserPreferences); err == nil &&
		json.Unmarshal(data, &state) == nil && state.Profile.LastUsed != nil {
		profile = *state.Profile.LastUsed
	}
	if !validChromiumProfile(profile) {
		return ""
	}
	var merged chromiumHomepagePrefs
	found := false
	for _, file := range []string{"Preferences", "Secure Preferences"} {
		data, err := readBrowserProfileFile(root.Open, filepath.Join(profile, file), maxBrowserPreferences)
		var prefs *chromiumHomepagePrefs
		if err != nil || json.Unmarshal(data, &prefs) != nil || prefs == nil {
			continue
		}
		found = true
		if prefs.Homepage.value != nil {
			merged.Homepage = prefs.Homepage
		}
		if prefs.IsNewTab.value != nil {
			merged.IsNewTab = prefs.IsNewTab
		}
		if prefs.Override.value != nil {
			merged.Override = prefs.Override
		}
		if prefs.Search.value != nil {
			merged.Search = prefs.Search
		}
	}
	if !found {
		return ""
	}
	if address := homepageURL(merged.Override.orZero()); address != "" {
		return address
	}
	if !merged.IsNewTab.orZero() {
		if address := homepageURL(merged.Homepage.orZero()); address != "" {
			return address
		}
	}
	if engine := merged.Search.orZero().Engine.value; engine != nil {
		if address := homepageURL(engine.NewTabURL.orZero()); address != "" {
			return address
		}
		template, err := url.Parse(strings.ReplaceAll(engine.URL.orZero(), "{google:baseURL}", "https://www.google.com/"))
		if err == nil && template.Host != "" {
			if address := homepageURL((&url.URL{Scheme: template.Scheme, Host: template.Host, Path: "/"}).String()); address != "" {
				return address
			}
		}
	}
	return fallback
}

func firefoxProfileDirectory() string {
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); filepath.IsAbs(appData) {
			return filepath.Join(appData, "Mozilla", "Firefox")
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "Firefox")
	}
	return filepath.Join(home, ".mozilla", "firefox")
}

var firefoxHomepagePref = regexp.MustCompile(`(?m)^user_pref\("browser\.startup\.homepage",\s*("(?:[^"\\]|\\.)*")\s*\);\s*$`)

func firefoxHomepage(directory string) string {
	if directory == "" {
		return ""
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return ""
	}
	defer root.Close()
	ini, err := readBrowserProfileFile(root.Open, "profiles.ini", maxBrowserPreferences)
	if err != nil {
		return ""
	}
	type section struct {
		name   string
		values map[string]string
	}
	var sections []section
	for line := range strings.Lines(string(ini)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sections = append(sections, section{line[1 : len(line)-1], make(map[string]string)})
		} else if len(sections) != 0 && !strings.HasPrefix(line, ";") && !strings.HasPrefix(line, "#") {
			if key, value, found := strings.Cut(line, "="); found && key != "" {
				sections[len(sections)-1].values[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	}
	var installed string
	var first, preferred map[string]string
	for _, section := range sections {
		switch {
		case installed == "" && strings.HasPrefix(section.name, "Install"):
			installed = section.values["Default"]
		case strings.HasPrefix(section.name, "Profile") && section.values["Path"] != "":
			if first == nil {
				first = section.values
			}
			if preferred == nil && section.values["Default"] == "1" {
				preferred = section.values
			}
		}
	}
	if preferred == nil {
		preferred = first
	}
	profile := installed
	open := root.Open
	if profile == "" {
		profile = preferred["Path"]
		if preferred["IsRelative"] == "0" {
			if !filepath.IsAbs(profile) {
				return ""
			}
			return readFirefoxHomepage(os.Open, filepath.Join(profile, "prefs.js"))
		}
	}
	if profile == "" || !filepath.IsLocal(profile) {
		return ""
	}
	for segment := range strings.FieldsFuncSeq(profile, func(character rune) bool { return character == '/' || character == '\\' }) {
		if segment == ".." {
			return ""
		}
	}
	return readFirefoxHomepage(open, filepath.Join(profile, "prefs.js"))
}

func readFirefoxHomepage(open func(string) (*os.File, error), path string) string {
	data, err := readBrowserProfileFile(open, path, maxBrowserPreferences)
	if err != nil {
		return ""
	}
	matches := firefoxHomepagePref.FindAllSubmatch(data, -1)
	var value string
	if len(matches) == 0 || json.Unmarshal(matches[len(matches)-1][1], &value) != nil {
		return ""
	}
	address, _, _ := strings.Cut(value, "|")
	return homepageURL(address)
}
