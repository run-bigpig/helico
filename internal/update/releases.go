package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/Masterminds/semver/v3"

	"helico/internal/protocol"
)

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type release struct {
	Tag        string  `json:"tag_name"`
	Notes      string  `json:"body"`
	Page       string  `json:"html_url"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

func releaseVersion(tag string) (*semver.Version, error) {
	return protocol.ParseAppVersion(tag)
}

func (r release) isPrerelease() bool {
	version, _ := releaseVersion(r.Tag)
	return r.Prerelease || version != nil && version.Prerelease() != ""
}

func chooseRelease(releases []release, current *semver.Version, prerelease bool) *release {
	var best *release
	var version *semver.Version
	for _, candidate := range releases {
		value, err := releaseVersion(candidate.Tag)
		if err != nil || candidate.Draft || (candidate.Prerelease || value.Prerelease() != "") && !prerelease ||
			!value.GreaterThan(current) || !hasPackage(candidate) {
			continue
		}
		if version == nil || value.GreaterThan(version) {
			best, version = &candidate, value
		}
	}
	return best
}

func hasPackage(candidate release) bool {
	prefix := "helico-" + strings.TrimPrefix(candidate.Tag, "v") + "-"
	for _, asset := range candidate.Assets {
		if strings.HasPrefix(asset.Name, prefix) && path.Base(asset.Name) == asset.Name {
			return true
		}
	}
	return false
}

func installer(candidate release, system, arch string, appImage bool) *asset {
	if arch == "amd64" && system != "linux" {
		arch = "x64"
	}
	var suffix string
	switch system {
	case "windows":
		suffix = "-windows-" + arch + ".exe"
	case "darwin":
		suffix = "-macos-" + arch + ".dmg"
	case "linux":
		if appImage {
			if arch == "amd64" {
				arch = "x86_64"
			}
			suffix = "-linux-" + arch + ".AppImage"
		} else {
			suffix = "-linux-" + arch + ".deb"
		}
	default:
		return nil
	}
	name := "helico-" + strings.TrimPrefix(candidate.Tag, "v") + suffix
	for _, asset := range candidate.Assets {
		if asset.Name == name {
			return &asset
		}
	}
	return nil
}

func checksum(digest string) (string, bool) {
	value, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(value) != 64 {
		return "", false
	}
	_, err := hex.DecodeString(value)
	return strings.ToLower(value), err == nil
}

func (u *Updater) get(ctx context.Context, address string) (*http.Response, error) {
	if !u.allowsURL(address) {
		return nil, fmt.Errorf("invalid update URL")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "helico/"+u.current.String())
	request.Header.Set("Accept", "application/vnd.github+json")
	return u.client.Do(request)
}

func (u *Updater) allowsURL(address string) bool {
	parsed, err := url.Parse(address)
	return err == nil && parsed.User == nil && parsed.Hostname() != "" &&
		(parsed.Scheme == "https" || u.loopback && parsed.Scheme == "http" && isLoopback(parsed.Hostname()))
}

func isLoopback(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func (u *Updater) fetchReleases(ctx context.Context, prerelease bool) ([]release, error) {
	endpoint := u.api + "/repos/" + u.options.Repository + "/releases?per_page=20"
	var releases []release
	for page := 1; ; page++ {
		address := endpoint
		if page > 1 {
			address = fmt.Sprintf("%s&page=%d", endpoint, page)
		}
		response, err := u.get(ctx, address)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			if page == 1 && (response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests) {
				return u.feedReleases(ctx, prerelease)
			}
			return nil, fmt.Errorf("GitHub %d", response.StatusCode)
		}
		var items []release
		err = json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&items)
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		releases = append(releases, items...)
		// Use the pagination relation while keeping requests on the configured API.
		if !strings.Contains(strings.Join(response.Header.Values("Link"), ","), `; rel="next"`) {
			return releases, nil
		}
	}
}

func (u *Updater) feedReleases(ctx context.Context, prerelease bool) ([]release, error) {
	site := "https://github.com/" + u.options.Repository
	response, err := u.get(ctx, site+"/releases.atom")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub %d", response.StatusCode)
	}
	var feed struct {
		Entries []struct {
			Links []struct {
				URL string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&feed); err != nil {
		return nil, err
	}
	releases := []release{}
	for _, entry := range feed.Entries {
		for _, link := range entry.Links {
			escaped, ok := strings.CutPrefix(link.URL, site+"/releases/tag/")
			if !ok {
				continue
			}
			tag, err := url.PathUnescape(escaped)
			if err != nil {
				continue
			}
			version, err := releaseVersion(tag)
			if err != nil || !version.GreaterThan(u.current) || version.Prerelease() != "" && !prerelease {
				continue
			}
			base := site + "/releases/download/" + url.PathEscape(tag)
			candidate := release{Tag: tag, Page: link.URL, Prerelease: version.Prerelease() != ""}
			candidate.Assets = u.releaseChecksums(ctx, base)
			releases = append(releases, candidate)
			break
		}
	}
	return releases, nil
}

func (u *Updater) releaseChecksums(ctx context.Context, base string) []asset {
	response, err := u.get(ctx, base+"/SHA256SUMS")
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil
	}
	assets := []asset{}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		sum, ok := checksum("sha256:" + fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if ok && name != "" && path.Base(name) == name && !strings.Contains(name, "\\") {
			assets = append(assets, asset{Name: name, URL: base + "/" + url.PathEscape(name), Digest: "sha256:" + sum})
		}
	}
	return assets
}
