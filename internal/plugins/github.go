package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/net/html"
)

var (
	githubRepository = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+$`)
	githubTagPrefix  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,79}$`)
	platformZIP      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,195}\.zip$`)
	versionedAsset   = regexp.MustCompile(`^(.+?)-v?([0-9]+\.[0-9]+\.[0-9]+)(-.+\.zip)$`)
	noNativeRelease  = errors.New("该仓库没有为当前系统和架构发布 Go 插件 ZIP")
)

type githubReleases struct{ client *http.Client }

type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
}

type GitHubPackages struct {
	Tag      string   `json:"tag"`
	Packages []string `json:"packages"`
}

type githubStatus int

func (status githubStatus) Error() string {
	return fmt.Sprintf("GitHub Release 请求失败：HTTP %d", status)
}

func releaseRateLimited(err error) bool {
	return err == githubStatus(http.StatusForbidden) || err == githubStatus(http.StatusTooManyRequests)
}

func newGitHubReleases() githubReleases {
	return githubReleases{client: &http.Client{
		Timeout: time.Minute,
		CheckRedirect: func(request *http.Request, previous []*http.Request) error {
			if len(previous) >= 5 || request.URL.Scheme != "https" || request.URL.User != nil {
				return errors.New("无效的 GitHub Release 跳转")
			}
			switch request.URL.Host {
			case "github.com", "api.github.com", "release-assets.githubusercontent.com",
				"objects.githubusercontent.com", "github-releases.githubusercontent.com":
				return nil
			default:
				return errors.New("Release 下载地址已离开 GitHub")
			}
		},
	}}
}

func validateReleaseSource(source Origin) error {
	if !githubRepository.MatchString(source.Repository) || len(source.Repository) > 200 ||
		strings.HasSuffix(source.Repository, "/.") || strings.HasSuffix(source.Repository, "/..") {
		return errors.New("GitHub 仓库需使用 owner/repository 格式")
	}
	if len(source.Tag) > 128 || strings.ContainsAny(source.Tag, "\x00\r\n") ||
		source.TagPrefix != "" && !githubTagPrefix.MatchString(source.TagPrefix) ||
		source.Asset != "" && !platformZIP.MatchString(source.Asset) {
		return errors.New("GitHub Release 标签或附件名称无效")
	}
	return nil
}

func (g githubReleases) request(ctx context.Context, address, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "helico")
	request.Header.Set("Accept", accept)
	response, err := g.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		if response.StatusCode == http.StatusNotFound {
			return nil, noNativeRelease
		}
		return nil, githubStatus(response.StatusCode)
	}
	return response, nil
}

func (g githubReleases) metadata(ctx context.Context, address string, out any) error {
	response, err := g.request(ctx, address, "application/vnd.github+json")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	const maxMetadata = 8 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadata+1))
	if err != nil {
		return err
	}
	if len(body) > maxMetadata || json.Unmarshal(body, out) != nil {
		return errors.New("GitHub Release 响应无效或过大")
	}
	return nil
}

func currentPlatform(name string) bool {
	return platformZIP.MatchString(name) && strings.HasSuffix(name, "-"+runtime.GOOS+"-"+runtime.GOARCH+".zip")
}

func selectPlatformAssets(release release, selected string) []asset {
	var matches []asset
	for _, item := range release.Assets {
		if currentPlatform(item.Name) && (selected == "" || selected == item.Name) {
			matches = append(matches, item)
		}
	}
	if len(matches) != 0 || selected == "" {
		return matches
	}
	stem := versionedAsset.FindStringSubmatch(selected)
	if stem != nil {
		for _, item := range release.Assets {
			candidate := versionedAsset.FindStringSubmatch(item.Name)
			if currentPlatform(item.Name) && candidate != nil && candidate[1] == stem[1] && candidate[3] == stem[3] {
				matches = append(matches, item)
			}
		}
	}
	return matches
}

func (g githubReleases) find(ctx context.Context, source Origin) (release, error) {
	if err := validateReleaseSource(source); err != nil {
		return release{}, err
	}
	found, err := g.findAPI(ctx, source)
	if releaseRateLimited(err) {
		return g.findSite(ctx, source)
	}
	return found, err
}

func (g githubReleases) findAPI(ctx context.Context, source Origin) (release, error) {
	base := "https://api.github.com/repos/" + source.Repository + "/releases"
	if source.Tag != "" || source.TagPrefix == "" && versionedAsset.FindStringSubmatch(source.Asset) == nil {
		endpoint := "/latest"
		if source.Tag != "" {
			endpoint = "/tags/" + url.PathEscape(source.Tag)
		}
		var selected release
		err := g.metadata(ctx, base+endpoint, &selected)
		if err == nil && (selected.Tag == "" || len(selected.Tag) > 128 || selected.Draft) {
			err = noNativeRelease
		}
		return selected, err
	}
	var releases []release
	for page := 1; page <= 10; page++ {
		var current []release
		address := fmt.Sprintf("%s?per_page=100&page=%d", base, page)
		if err := g.metadata(ctx, address, &current); err != nil {
			return release{}, err
		}
		releases = append(releases, current...)
		if len(current) < 100 {
			return latestMatchingRelease(releases, source)
		}
	}
	return release{}, errors.New("仓库发布记录过多，请指定插件的 Release 标签")
}

func latestMatchingRelease(releases []release, source Origin) (release, error) {
	var selected release
	var latest *semver.Version
	for _, candidate := range releases {
		if candidate.Draft || candidate.Prerelease || candidate.Tag == "" || len(candidate.Tag) > 128 {
			continue
		}
		matches := selectPlatformAssets(candidate, source.Asset)
		if len(matches) == 0 {
			continue
		}
		var version string
		if source.TagPrefix != "" {
			var found bool
			version, found = strings.CutPrefix(candidate.Tag, source.TagPrefix)
			if !found {
				continue
			}
		} else if len(matches) == 1 {
			if zip := versionedAsset.FindStringSubmatch(matches[0].Name); zip != nil {
				version = zip[2]
			}
		}
		parsed, err := semver.StrictNewVersion(version)
		if err == nil && parsed.Prerelease() == "" && (latest == nil || latest.LessThan(parsed)) {
			latest, selected = parsed, candidate
		}
	}
	if latest == nil {
		return release{}, noNativeRelease
	}
	return selected, nil
}

func (g githubReleases) findSite(ctx context.Context, source Origin) (release, error) {
	folder := "/" + source.Repository + "/releases"
	tagPath := folder + "/tag/"
	if source.Tag != "" {
		return g.siteRelease(ctx, folder, source.Tag)
	}
	if source.TagPrefix == "" && versionedAsset.FindStringSubmatch(source.Asset) == nil {
		response, err := g.request(ctx, "https://github.com"+folder+"/latest", "text/html")
		if err != nil {
			return release{}, err
		}
		response.Body.Close()
		tag, found := strings.CutPrefix(response.Request.URL.Path, tagPath)
		if !found || tag == "" || len(tag) > 128 {
			return release{}, noNativeRelease
		}
		return g.siteRelease(ctx, folder, tag)
	}
	var releases []release
	seen := map[string]bool{}
	for page := 1; page <= 10; page++ {
		address := fmt.Sprintf("https://github.com%s?page=%d", folder, page)
		links, next, err := g.siteLinks(ctx, address)
		if err != nil {
			return release{}, err
		}
		for _, link := range links {
			tag, found := strings.CutPrefix(link.Path, tagPath)
			if !found || tag == "" || len(tag) > 128 || seen[tag] {
				continue
			}
			seen[tag] = true
			if source.TagPrefix != "" {
				version, found := strings.CutPrefix(tag, source.TagPrefix)
				parsed, err := semver.StrictNewVersion(version)
				if !found || err != nil || parsed.Prerelease() != "" {
					continue
				}
			}
			candidate, err := g.siteRelease(ctx, folder, tag)
			if err != nil {
				return release{}, err
			}
			releases = append(releases, candidate)
			if len(releases) == 20 {
				return latestMatchingRelease(releases, source)
			}
		}
		if !next {
			return latestMatchingRelease(releases, source)
		}
	}
	return release{}, errors.New("仓库发布记录过多，请指定插件的 Release 标签")
}

func (g githubReleases) siteRelease(ctx context.Context, folder, tag string) (release, error) {
	links, _, err := g.siteLinks(ctx, "https://github.com"+folder+"/expanded_assets/"+url.PathEscape(tag))
	if err != nil {
		return release{}, err
	}
	selected := release{Tag: tag}
	seen := map[string]bool{}
	for _, link := range links {
		name, found := strings.CutPrefix(link.Path, folder+"/download/"+tag+"/")
		if found && currentPlatform(name) && !seen[name] {
			selected.Assets = append(selected.Assets, asset{Name: name, URL: "https://github.com" + link.EscapedPath()})
			seen[name] = true
		}
	}
	return selected, nil
}

func (g githubReleases) siteLinks(ctx context.Context, address string) ([]url.URL, bool, error) {
	response, err := g.request(ctx, address, "text/html")
	if err != nil {
		return nil, false, err
	}
	defer response.Body.Close()
	const maxHTML = 8 * 1024 * 1024
	reader := &io.LimitedReader{R: response.Body, N: maxHTML + 1}
	parser := html.NewTokenizer(reader)
	var links []url.URL
	next := false
	for {
		switch parser.Next() {
		case html.ErrorToken:
			if reader.N == 0 {
				return nil, false, errors.New("GitHub Release 页面过大")
			}
			if err := parser.Err(); err != io.EOF {
				return nil, false, err
			}
			return links, next, nil
		case html.StartTagToken:
			token := parser.Token()
			if token.Data != "a" {
				continue
			}
			for _, attribute := range token.Attr {
				if attribute.Key == "rel" && attribute.Val == "next" {
					next = true
				}
				if attribute.Key == "href" && strings.HasPrefix(attribute.Val, "/") {
					link, err := url.Parse(attribute.Val)
					if err == nil && link.Host == "" && link.RawQuery == "" && link.Fragment == "" {
						links = append(links, *link)
					}
				}
			}
		}
	}
}

func (g githubReleases) packages(ctx context.Context, repository string) (GitHubPackages, error) {
	release, err := g.find(ctx, Origin{Kind: "github", Repository: repository})
	if err != nil {
		return GitHubPackages{}, err
	}
	list := GitHubPackages{Tag: release.Tag, Packages: []string{}}
	for _, item := range selectPlatformAssets(release, "") {
		list.Packages = append(list.Packages, item.Name)
	}
	slices.Sort(list.Packages)
	list.Packages = slices.Compact(list.Packages)
	if len(list.Packages) == 0 {
		return GitHubPackages{}, noNativeRelease
	}
	if len(list.Packages) > 50 {
		return GitHubPackages{}, errors.New("Release 包含过多插件 ZIP，请指定附件名称")
	}
	return list, nil
}

func (g githubReleases) stage(ctx context.Context, source Origin, destination string) error {
	release, err := g.find(ctx, source)
	if err != nil {
		return err
	}
	matches := selectPlatformAssets(release, source.Asset)
	if len(matches) != 1 {
		if len(matches) == 0 {
			return noNativeRelease
		}
		return errors.New("Release 包含多个适用的 Go 插件 ZIP，请指定附件名称")
	}
	selected := matches[0]
	address, err := url.Parse(selected.URL)
	expectedPath := "/" + source.Repository + "/releases/download/" + release.Tag + "/" + selected.Name
	if err != nil || address.Scheme != "https" || address.Host != "github.com" || address.User != nil ||
		!strings.EqualFold(address.Path, expectedPath) || address.RawQuery != "" || address.Fragment != "" {
		return errors.New("Release 下载地址不属于指定仓库和标签")
	}
	response, err := g.request(ctx, address.String(), "application/octet-stream")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.ContentLength > maxPackageBytes {
		return errors.New("插件下载过大")
	}
	file, err := os.CreateTemp(filepath.Dir(destination), ".release-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	read, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxPackageBytes+1))
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if read > maxPackageBytes {
		return errors.New("插件下载过大")
	}
	if selected.Digest != "" && selected.Digest != "sha256:"+hex.EncodeToString(hash.Sum(nil)) {
		return errors.New("GitHub Release 的插件 ZIP 校验值不匹配")
	}
	return stagePackage(file.Name(), destination)
}
