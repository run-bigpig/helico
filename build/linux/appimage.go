package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Masterminds/semver/v3"
)

func buildAppImage(payload, output, version string) (string, error) {
	if _, err := semver.StrictNewVersion(version); err != nil {
		return "", err
	}
	if err := validatePayload(payload); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp("", "helico-AppDir-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0755); err != nil {
		return "", err
	}
	for _, dir := range []string{"usr/bin", "usr/lib/helico"} {
		if err := os.MkdirAll(filepath.Join(stage, dir), 0755); err != nil {
			return "", err
		}
	}
	for _, file := range []struct {
		source, target string
		mode           os.FileMode
	}{
		{"build/linux/AppRun", "AppRun", 0755},
		{"build/linux/dev.helico.desktop", "dev.helico.desktop", 0644},
		{"build/linux/helico.png", "helico.png", 0644},
		{filepath.Join(payload, "helico-helper"), "usr/bin/helico-helper", 0755},
	} {
		if err := copyFile(file.source, filepath.Join(stage, file.target), file.mode); err != nil {
			return "", err
		}
	}
	archive := filepath.Join(stage, "usr/lib/helico/payload.tar")
	if err := archivePayload(payload, archive); err != nil {
		return "", err
	}
	sum, err := archiveDigest(archive)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "usr/lib/helico/payload.sha256"), []byte(sum+"\n"), 0644); err != nil {
		return "", err
	}

	if err := os.MkdirAll(output, 0755); err != nil {
		return "", err
	}
	artifact, err := filepath.Abs(filepath.Join(output, "helico-"+version+"-linux-x86_64.AppImage"))
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(output, ".helico-appimage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	work := filepath.Join(dir, filepath.Base(artifact))
	args := []string{"--no-appstream"}
	if runtime := os.Getenv("APPIMAGE_RUNTIME_FILE"); runtime != "" {
		args = append(args, "--runtime-file", runtime)
	}
	args = append(args, stage, work)
	command := exec.Command("appimagetool", args...)
	command.Env = append(os.Environ(), "ARCH=x86_64", "APPIMAGE_EXTRACT_AND_RUN=1")
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Run(); err != nil {
		return "", err
	}
	return artifact, os.Rename(work, artifact)
}

func archiveDigest(path string) (string, error) {
	input, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer input.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
