package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"helico/internal/protocol"
)

const (
	updateCacheKey    = "android-update"
	updateAPKCacheDir = "helico-updates"
)

type androidUpdateDevice struct {
	Version  string   `json:"version"`
	ABIs     []string `json:"abis"`
	CacheDir string   `json:"cacheDir"`
}

type androidUpdatePlatform interface {
	androidUpdateInfo(context.Context) (androidUpdateDevice, error)
	installAndroidUpdate(context.Context, string, string) (string, error)
}

type AndroidUpdateStatus struct {
	Installed  string `json:"installed"`
	Available  string `json:"available,omitempty"`
	Downloaded bool   `json:"downloaded,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

type androidUpdateCheck struct {
	At         time.Time      `json:"at"`
	Repository string         `json:"repository"`
	Installed  string         `json:"installed"`
	Update     *androidUpdate `json:"update"`
}

type androidUpdater struct {
	mu         sync.Mutex
	loaded     bool
	check      androidUpdateCheck
	downloaded string
}

func (service *RemoteService) updateAccess() (androidUpdatePlatform, encryptedStorage, error) {
	platform, ok := service.platform.(androidUpdatePlatform)
	if !ok {
		return nil, encryptedStorage{}, nil
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := service.available(); err != nil {
		return nil, encryptedStorage{}, err
	}
	return platform, service.storage, nil
}

func (service *RemoteService) CheckUpdate(ctx context.Context, manual bool) (*AndroidUpdateStatus, error) {
	updater := &service.updater
	updater.mu.Lock()
	defer updater.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	platform, storage, err := service.updateAccess()
	if err != nil || platform == nil {
		return nil, err
	}
	device, err := platform.androidUpdateInfo(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := protocol.ParseAppVersion(device.Version); err != nil || len(device.ABIs) == 0 || !filepath.IsAbs(device.CacheDir) {
		return nil, errors.New("invalid installed Android app information")
	}
	repository := protocol.DesktopRepository()
	if !updater.loaded {
		_ = os.Remove(filepath.Join(device.CacheDir, updateAPKCacheDir, "update.part"))
		var saved androidUpdateCheck
		if storage.read(updateCacheKey, 16<<10, &saved) == nil {
			updater.check = saved
		}
		updater.loaded = true
	}
	if updater.check.Installed != device.Version || updater.check.Repository != repository {
		pruneUpdateAPKs(filepath.Join(device.CacheDir, updateAPKCacheDir), "")
		updater.check = androidUpdateCheck{Installed: device.Version, Repository: repository}
		updater.downloaded = ""
	}
	status := &AndroidUpdateStatus{Installed: device.Version}
	elapsed := time.Since(updater.check.At)
	if manual || elapsed < 0 || elapsed >= 24*time.Hour {
		var update *androidUpdate
		var checkErr error
		if repository == "" {
			checkErr = errors.New("invalid project release repository")
		} else {
			update, checkErr = discoverAndroidUpdate(ctx, mobileUpdateClient, repository, device)
		}
		switch {
		case checkErr == nil:
			updater.check.Update, updater.check.At = update, time.Now()
			_ = storage.write(updateCacheKey, updater.check)
		case errors.Is(checkErr, errUpdateIntegrity):
			updater.check.Update, updater.check.At = nil, time.Time{}
			_ = storage.write(updateCacheKey, updater.check)
			if manual {
				status.Problem = "unverified"
			}
		case manual:
			status.Problem = "check-failed"
		}
	}
	if update := updater.check.Update; update != nil {
		status.Available = update.Version
		status.Downloaded = updater.downloaded == update.SHA256
	}
	return status, nil
}

func (service *RemoteService) DownloadUpdate(ctx context.Context, version string) error {
	updater := &service.updater
	updater.mu.Lock()
	defer updater.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	_, device, update, err := service.selectedAndroidUpdate(ctx, version)
	if err != nil {
		return err
	}
	updater.downloaded = ""
	if err := downloadAndroidUpdate(ctx, mobileUpdateClient, updater.check.Repository, device, *update); err != nil {
		return err
	}
	updater.downloaded = update.SHA256
	return nil
}

func (service *RemoteService) InstallUpdate(ctx context.Context, version string) (string, error) {
	updater := &service.updater
	updater.mu.Lock()
	defer updater.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	platform, device, update, err := service.selectedAndroidUpdate(ctx, version)
	if err != nil {
		return "", err
	}
	apk := filepath.Join(device.CacheDir, updateAPKCacheDir, update.SHA256+".apk")
	if updater.downloaded != update.SHA256 || !verifiedUpdateAPK(apk, *update) {
		updater.downloaded = ""
		return "download-required", nil
	}
	if _, _, err := service.updateAccess(); err != nil {
		return "", err
	}
	return platform.installAndroidUpdate(ctx, version, update.SHA256)
}

func (service *RemoteService) selectedAndroidUpdate(ctx context.Context, version string) (androidUpdatePlatform, androidUpdateDevice, *androidUpdate, error) {
	platform, _, err := service.updateAccess()
	if err != nil {
		return nil, androidUpdateDevice{}, nil, err
	}
	check := service.updater.check
	update := check.Update
	if platform == nil || update == nil || update.Version != version || check.Repository == "" || check.Repository != protocol.DesktopRepository() {
		return nil, androidUpdateDevice{}, nil, errors.New("no matching Android update")
	}
	device, err := platform.androidUpdateInfo(ctx)
	if err != nil {
		return nil, androidUpdateDevice{}, nil, err
	}
	installed, installedErr := protocol.ParseAppVersion(device.Version)
	candidate, candidateErr := protocol.ParseAppVersion(version)
	asset := compatibleAPK(version, []releaseAPK{{Name: update.Name, State: "uploaded"}}, device.ABIs)
	if device.Version != check.Installed || installedErr != nil || candidateErr != nil || !candidate.GreaterThan(installed) ||
		!filepath.IsAbs(device.CacheDir) || len(device.ABIs) == 0 || asset == nil ||
		update.Size <= 0 || update.Size > maxUpdateAPK || !validUpdateChecksum(update.SHA256) {
		return nil, androidUpdateDevice{}, nil, errors.New("Android update no longer matches this installation")
	}
	return platform, device, update, nil
}

func verifiedUpdateAPK(path string, update androidUpdate) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != update.Size {
		return false
	}
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, update.Size+1))
	return err == nil && size == update.Size && hex.EncodeToString(hash.Sum(nil)) == update.SHA256
}

func downloadAndroidUpdate(ctx context.Context, client *http.Client, repository string, device androidUpdateDevice, update androidUpdate) error {
	directory := filepath.Join(device.CacheDir, updateAPKCacheDir)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	name := update.SHA256 + ".apk"
	apk := filepath.Join(directory, name)
	partial := filepath.Join(directory, "update.part")
	defer os.Remove(partial)
	if verifiedUpdateAPK(apk, update) && apkSupportsDevice(apk, device.ABIs) {
		return ctx.Err()
	}
	response, err := openUpdateResponse(ctx, client, releaseAssetURL(repository, update.Version, update.Name))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.ContentLength >= 0 && response.ContentLength != update.Size {
		return errUpdateIntegrity
	}
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, update.Size+1))
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if size != update.Size || hex.EncodeToString(hash.Sum(nil)) != update.SHA256 || !apkSupportsDevice(partial, device.ABIs) {
		return errUpdateIntegrity
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(partial, apk); err != nil {
		return err
	}
	pruneUpdateAPKs(directory, name)
	return nil
}

func pruneUpdateAPKs(directory, keep string) {
	entries, _ := os.ReadDir(directory)
	for _, entry := range entries {
		name := entry.Name()
		if checksum, apk := strings.CutSuffix(name, ".apk"); apk && name != keep && validUpdateChecksum(checksum) {
			_ = os.Remove(filepath.Join(directory, name))
		}
	}
}

func apkSupportsDevice(path string, abis []string) bool {
	apk, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer apk.Close()
	for _, entry := range apk.File {
		lib, ok := strings.CutPrefix(entry.Name, "lib/")
		abi, name, hasABI := strings.Cut(lib, "/")
		if ok && hasABI && !strings.Contains(name, "/") && strings.HasSuffix(name, ".so") && slices.Contains(abis, abi) {
			return true
		}
	}
	return false
}
