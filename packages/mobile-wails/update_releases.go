package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"helico/internal/protocol"
)

const (
	mobileTagPrefix = "mobile-v"
	maxUpdateAPK    = 256 << 20
)

var errUpdateIntegrity = errors.New("could not verify the Android update")

type mobileRelease struct {
	Tag    string       `json:"tag_name"`
	Draft  bool         `json:"draft"`
	Assets []releaseAPK `json:"assets"`
}

type releaseAPK struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

type androidUpdate struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

var mobileUpdateClient = &http.Client{
	CheckRedirect: func(request *http.Request, previous []*http.Request) error {
		address := request.URL
		if len(previous) >= 5 || address.Scheme != "https" || address.User != nil {
			return errors.New("invalid GitHub release redirect")
		}
		switch address.Host {
		case "github.com", "api.github.com", "release-assets.githubusercontent.com",
			"objects.githubusercontent.com", "github-releases.githubusercontent.com":
			return nil
		default:
			return errors.New("release redirect left GitHub")
		}
	},
}

func openUpdateResponse(ctx context.Context, client *http.Client, address string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "helico-mobile")
	if request.URL.Host == "api.github.com" {
		request.Header.Set("Accept", "application/vnd.github+json")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("GitHub release request: HTTP %d", response.StatusCode)
	}
	return response, nil
}

func readUpdateResponse(ctx context.Context, client *http.Client, address string, limit int64) ([]byte, error) {
	response, err := openUpdateResponse(ctx, client, address)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if int64(len(body)) > limit {
		return nil, errors.New("GitHub release response exceeds the size limit")
	}
	return body, err
}

func compatibleAPK(version string, assets []releaseAPK, abis []string) *releaseAPK {
	prefix := "helico-" + version + "-android"
	for _, abi := range abis {
		switch abi {
		case "arm64-v8a", "armeabi-v7a", "x86_64", "x86":
			for _, asset := range assets {
				if asset.Name == prefix+"-"+abi+".apk" && asset.State == "uploaded" {
					return &asset
				}
			}
		}
	}
	for _, name := range []string{prefix + "-universal.apk", prefix + ".apk"} {
		for _, asset := range assets {
			if asset.Name == name && asset.State == "uploaded" {
				return &asset
			}
		}
	}
	return nil
}

func releaseAssetURL(repository, version, name string) string {
	return "https://github.com/" + repository + "/releases/download/" + url.PathEscape(mobileTagPrefix+version) + "/" + url.PathEscape(name)
}

func discoverAndroidUpdate(ctx context.Context, client *http.Client, repository string, device androidUpdateDevice) (*androidUpdate, error) {
	installed, err := protocol.ParseAppVersion(device.Version)
	if err != nil {
		return nil, err
	}
	endpoint := "https://api.github.com/repos/" + repository + "/releases?per_page=30"
	data, err := readUpdateResponse(ctx, client, endpoint, 8<<20)
	if err != nil {
		return nil, err
	}
	var releases []mobileRelease
	if err := json.Unmarshal(data, &releases); err != nil || releases == nil {
		return nil, errors.New("invalid GitHub release list")
	}

	var selected *releaseAPK
	var selectedRelease mobileRelease
	var selectedVersion string
	best := installed
	for _, release := range releases {
		version, mobile := strings.CutPrefix(release.Tag, mobileTagPrefix)
		if !mobile || release.Draft {
			continue
		}
		parsed, err := protocol.ParseAppVersion(version)
		if err != nil || !parsed.GreaterThan(best) {
			continue
		}
		asset := compatibleAPK(version, release.Assets, device.ABIs)
		if asset != nil {
			selected, selectedRelease, selectedVersion, best = asset, release, version, parsed
		}
	}
	if selected == nil {
		return nil, nil
	}
	if selected.Size <= 0 || selected.Size > maxUpdateAPK {
		return nil, errUpdateIntegrity
	}
	var checksum string
	if selected.Digest != "" {
		if value, ok := strings.CutPrefix(selected.Digest, "sha256:"); ok && validUpdateChecksum(value) {
			checksum = strings.ToLower(value)
		}
	} else {
		for _, asset := range selectedRelease.Assets {
			if asset.Name != "SHA256SUMS" || asset.State != "uploaded" {
				continue
			}
			data, err := readUpdateResponse(ctx, client, releaseAssetURL(repository, selectedVersion, asset.Name), 1<<20)
			if err != nil {
				return nil, err
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != selected.Name {
					continue
				}
				value := strings.ToLower(fields[0])
				if !validUpdateChecksum(value) || checksum != "" && checksum != value {
					return nil, errUpdateIntegrity
				}
				checksum = value
			}
			break
		}
	}
	if checksum == "" {
		return nil, errUpdateIntegrity
	}
	return &androidUpdate{Version: selectedVersion, Name: selected.Name, Size: selected.Size, SHA256: checksum}, nil
}

func validUpdateChecksum(checksum string) bool {
	if len(checksum) != 64 {
		return false
	}
	_, err := hex.DecodeString(checksum)
	return err == nil
}
