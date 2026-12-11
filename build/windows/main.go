package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/uuid"

	"helico/internal/protocol"
	"helico/internal/remotebundle"
)

// Derive a stable uninstall key from the desktop bundle identifier.
var nsisNamespace = uuid.MustParse("50e065bc-3134-11e6-9bab-38c9862bdaf3")

func main() {
	payload := flag.String("payload", "bin/release/helico-windows-amd64/packed", "complete Windows release payload")
	out := flag.String("out", "bin/release", "artifact directory")
	version := flag.String("version", protocol.AppVersion, "release version")
	testKey := flag.String("test-key", "", "use a separate UUID and skip shortcuts for an isolated installer test")
	flag.Parse()
	artifact, err := build(*payload, *out, *version, *testKey)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(artifact)
}

func build(payload, output, version, testKey string) (string, error) {
	release, err := semver.StrictNewVersion(version)
	if err != nil || release.Major() > 65535 || release.Minor() > 65535 || release.Patch() > 65535 {
		return "", errors.New("version must be a semver version representable in Windows installer metadata")
	}
	payload, err = filepath.Abs(payload)
	if err != nil {
		return "", err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return "", err
	}
	if err := validateWindowsPayload(payload); err != nil {
		return "", err
	}
	id, err := payloadFingerprint(payload)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		return "", err
	}
	artifactName := "helico-" + version + "-windows-x64"
	installKey := uuid.NewSHA1(nsisNamespace, []byte(protocol.DesktopID)).String()
	args := []string{"-V2"}
	if testKey != "" {
		if _, err := uuid.Parse(testKey); err != nil || len(testKey) != 36 || strings.EqualFold(testKey, installKey) {
			return "", errors.New("installer test key must be a separate UUID")
		}
		args = append(args, "-DTEST_INSTALLER")
		artifactName += "-test"
		installKey = testKey
	}
	artifact := filepath.Join(output, artifactName+".exe")
	stage, err := os.MkdirTemp(output, ".helico-nsis-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	work := filepath.Join(stage, artifactName+".exe")
	// NSIS defines are substituted in quoted source strings.
	for _, path := range []string{payload, work} {
		if strings.ContainsAny(path, "\"$\r\n") {
			return "", errors.New("installer paths cannot contain quotation marks, dollar signs, or newlines")
		}
	}
	closeDesktops := filepath.Join(stage, "helico-close.exe")
	compile := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", closeDesktops, "./build/windows/close-desktops")
	compile.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	compile.Stdout, compile.Stderr = os.Stderr, os.Stderr
	if err := compile.Run(); err != nil {
		return "", fmt.Errorf("build Windows desktop shutdown helper: %w", err)
	}
	metadata := fmt.Sprintf("%d.%d.%d.0", release.Major(), release.Minor(), release.Patch())
	args = append(args, "-DAPP_VERSION="+version, "-DNUMERIC_VERSION="+metadata, "-DAPP_KEY="+installKey,
		"-DPAYLOAD_DIR="+filepath.ToSlash(payload), "-DPAYLOAD_ID="+version+"-"+id, "-DPAYLOAD_FINGERPRINT="+id,
		"-DCLOSE_DESKTOPS="+filepath.ToSlash(closeDesktops),
		"-DOUT_FILE="+filepath.ToSlash(work),
		filepath.Join("build", "windows", "installer.nsi"))
	command := exec.Command("makensis", args...)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("build NSIS installer: %w", err)
	}
	return artifact, os.Rename(work, artifact)
}

func validateWindowsPayload(payload string) error {
	node := "mcp-runtime/node-v" + protocol.MCPNodeVersion
	required := []string{"helico.exe", "helico-core.exe", "helico-daemon.exe", "helico-helper.exe",
		"helico-channel-gateway.exe", "helico-gateway.exe", "helico-mcp.exe", "helico-image.exe", "LICENSE", node + "/node.exe", node + "/LICENSE",
		node + "/.distribution-sha256", node + "/node_modules/npm/bin/npm-cli.js", node + "/node_modules/npm/bin/npx-cli.js"}
	for _, name := range required {
		info, err := os.Stat(filepath.Join(payload, filepath.FromSlash(name)))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("missing release payload file %s", name)
		}
	}
	for _, arch := range []string{"linux-amd64", "linux-arm64"} {
		name := filepath.Join(payload, "remote", arch+".tar.gz")
		if err := remotebundle.ValidateArchive(name); err != nil {
			return fmt.Errorf("invalid %s remote release: %w", arch, err)
		}
	}
	return nil
}

var safeWindowsPath = regexp.MustCompile(`^[^<>:"|?*\x00-\x1f]+$`)

func payloadFingerprint(root string) (string, error) {
	hash := sha256.New()
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("release payload must use regular files and link manifests: %s", file)
		}
		name, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		if !safeWindowsPath.MatchString(name) {
			return fmt.Errorf("invalid Windows path in payload: %s", name)
		}
		name = filepath.ToSlash(name)
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00", name, info.Size())
		source, err := os.Open(file)
		if err != nil {
			return err
		}
		_, err = io.Copy(hash, source)
		return errors.Join(err, source.Close())
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)[:8]), nil
}
