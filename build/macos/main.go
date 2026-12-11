package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/protocol"
	"helico/internal/remotebundle"
)

var backendPrograms = []string{
	"helico-core", "helico-daemon", "helico-helper", "helico-channel-gateway", "helico-gateway", "helico-mcp", "helico-image",
}

func main() {
	payload := flag.String("payload", "bin/release/helico-macos-"+runtime.GOARCH+"/payload", "complete macOS release payload")
	output := flag.String("out", "bin/release", "artifact directory")
	arch := flag.String("arch", runtime.GOARCH, "amd64 or arm64")
	version := flag.String("version", protocol.AppVersion, "release version")
	defaultIdentity := os.Getenv("HELICO_MACOS_SIGNING_IDENTITY")
	if defaultIdentity == "" {
		defaultIdentity = "-"
	}
	identity := flag.String("signing-identity", defaultIdentity, "macOS code signing identity")
	notaryProfile := flag.String("notary-profile", os.Getenv("HELICO_MACOS_NOTARY_PROFILE"), "notarytool keychain profile")
	flag.Parse()
	artifact, err := buildDMG(*payload, *output, *arch, *version, *identity, *notaryProfile)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(artifact)
}

func buildDMG(payload, output, arch, version, identity, notaryProfile string) (string, error) {
	release, err := semver.StrictNewVersion(version)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("DMG packaging uses hdiutil on macOS")
	}
	if arch != "amd64" && arch != "arm64" {
		return "", fmt.Errorf("unsupported macOS architecture %q", arch)
	}
	if strings.TrimSpace(identity) == "" {
		return "", fmt.Errorf("missing macOS signing identity")
	}
	if identity == "-" && notaryProfile != "" {
		return "", fmt.Errorf("notarization requires a Developer ID Application signing identity")
	}
	if err := validatePayload(payload); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp("", "helico-dmg-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	volume := filepath.Join(stage, "volume")
	app := filepath.Join(volume, "helico.app")
	programs := filepath.Join(app, "Contents", "MacOS")
	resources := filepath.Join(app, "Contents", "Resources")
	for _, dir := range []string{programs, resources} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", err
		}
	}
	if err := run("ditto", payload, resources); err != nil {
		return "", err
	}
	for _, name := range append([]string{"helico"}, backendPrograms...) {
		if err := os.Rename(filepath.Join(resources, name), filepath.Join(programs, name)); err != nil {
			return "", err
		}
	}
	if err := makeIcon(filepath.Join(stage, "helico.iconset"), filepath.Join(resources, "helico.icns")); err != nil {
		return "", err
	}
	numeric := fmt.Sprintf("%d.%d.%d", release.Major(), release.Minor(), release.Patch())
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(fmt.Sprintf(infoPlist, numeric, numeric)), 0644); err != nil {
		return "", err
	}
	if err := os.Symlink("/Applications", filepath.Join(volume, "Applications")); err != nil {
		return "", err
	}
	if err := signBundle(stage, app, programs, resources, identity); err != nil {
		return "", err
	}
	if err := run("codesign", "--verify", "--deep", "--strict", app); err != nil {
		return "", err
	}

	if err := os.MkdirAll(output, 0755); err != nil {
		return "", err
	}
	if arch == "amd64" {
		arch = "x64"
	}
	name := "helico-" + version + "-macos-" + arch + ".dmg"
	artifact, err := filepath.Abs(filepath.Join(output, name))
	if err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(output, ".helico-dmg-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	work := filepath.Join(temp, name)
	if err := createDiskImage(volume, work); err != nil {
		return "", err
	}
	if identity != "-" {
		if err := run("codesign", "--force", "--timestamp", "--sign", identity, work); err != nil {
			return "", err
		}
		if err := run("codesign", "--verify", "--strict", work); err != nil {
			return "", err
		}
	}
	if notaryProfile != "" {
		if err := notarize(work, notaryProfile); err != nil {
			return "", err
		}
	}
	return artifact, os.Rename(work, artifact)
}

func createDiskImage(volume, image string) error {
	const attempts = 3
	for attempt := 1; ; attempt++ {
		command := exec.Command("hdiutil", "create", "-volname", "helico", "-srcfolder", volume, "-format", "UDZO", image)
		output, err := command.CombinedOutput()
		_, _ = os.Stderr.Write(output)
		if err == nil {
			return nil
		}
		if attempt == attempts || !strings.Contains(string(output), "hdiutil: create failed - Resource busy") {
			return fmt.Errorf("hdiutil create: %w", err)
		}
		if err := os.Remove(image); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove partial disk image: %w", err)
		}
		time.Sleep(8 * time.Second)
	}
}

func signBundle(stage, app, programs, resources, identity string) error {
	args := []string{"--force", "--sign", identity}
	if identity != "-" {
		args = append(args, "--timestamp", "--options", "runtime")
	}
	for _, name := range backendPrograms {
		if err := run("codesign", append(args, filepath.Join(programs, name))...); err != nil {
			return err
		}
	}
	if identity != "-" {
		entitlements := filepath.Join(stage, "mcp-node-entitlements.plist")
		if err := os.WriteFile(entitlements, []byte(nodeEntitlements), 0600); err != nil {
			return err
		}
		node := filepath.Join(resources, "mcp-runtime", "node-v"+protocol.MCPNodeVersion, "bin", "node")
		if err := run("codesign", append(args, "--entitlements", entitlements, node)...); err != nil {
			return err
		}
	}
	return run("codesign", append(args, app)...)
}

func notarize(artifact, profile string) error {
	command := exec.Command("xcrun", "notarytool", "submit", artifact, "--keychain-profile", profile, "--wait", "--output-format", "json")
	command.Stderr = os.Stderr
	body, err := command.Output()
	if err != nil {
		return fmt.Errorf("notarytool submit: %w", err)
	}
	var result struct{ ID, Status string }
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("read notarization result: %w", err)
	}
	if result.ID == "" || result.Status != "Accepted" {
		return fmt.Errorf("notarization %s returned status %q", result.ID, result.Status)
	}
	if err := run("xcrun", "stapler", "staple", artifact); err != nil {
		return err
	}
	return run("xcrun", "stapler", "validate", artifact)
}

func validatePayload(payload string) error {
	node := "mcp-runtime/node-v" + protocol.MCPNodeVersion
	required := append([]string{"helico", "LICENSE", node + "/bin/node", node + "/bin/npm", node + "/bin/npx"}, backendPrograms...)
	for _, file := range required {
		info, err := os.Stat(filepath.Join(payload, file))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("missing macOS release file %s", file)
		}
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if err := remotebundle.ValidateArchive(filepath.Join(payload, "remote", "linux-"+arch+".tar.gz")); err != nil {
			return err
		}
	}
	return nil
}

func makeIcon(directory, output string) error {
	if err := os.Mkdir(directory, 0755); err != nil {
		return err
	}
	for _, size := range []int{16, 32, 128, 256, 512} {
		for _, scale := range []int{1, 2} {
			dimension := strconv.Itoa(size * scale)
			name := fmt.Sprintf("icon_%dx%d", size, size)
			if scale == 2 {
				name += "@2x"
			}
			if err := run("sips", "-z", dimension, dimension, "build/macos/helico.png", "--out",
				filepath.Join(directory, name+".png")); err != nil {
				return err
			}
		}
	}
	return run("iconutil", "-c", "icns", "-o", output, directory)
}

func run(name string, args ...string) error {
	command := exec.Command(name, args...)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Retain the upstream Node runtime exceptions for MCP. The distribution's debugger
// entitlement (get-task-allow) is excluded from the notarized copy.
const nodeEntitlements = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>com.apple.security.cs.allow-jit</key><true/>
  <key>com.apple.security.cs.allow-unsigned-executable-memory</key><true/>
  <key>com.apple.security.cs.disable-executable-page-protection</key><true/>
  <key>com.apple.security.cs.allow-dyld-environment-variables</key><true/>
  <key>com.apple.security.cs.disable-library-validation</key><true/>
</dict>
</plist>
`

const infoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>dev.helico.desktop</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleName</key><string>Helico</string>
  <key>CFBundleDisplayName</key><string>袖蝶 Helico</string>
  <key>CFBundleExecutable</key><string>helico</string>
  <key>CFBundleIconFile</key><string>helico.icns</string>
  <key>CFBundleShortVersionString</key><string>%s</string>
  <key>CFBundleVersion</key><string>%s</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.developer-tools</string>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
`
