package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Masterminds/semver/v3"
	"helico/internal/protocol"
)

func main() {
	payload := flag.String("payload", "bin/release/helico-linux-amd64/payload", "complete Linux release payload")
	output := flag.String("out", "bin/release", "artifact directory")
	version := flag.String("version", protocol.AppVersion, "release version")
	format := flag.String("format", "deb", "deb or AppImage")
	flag.Parse()
	var path string
	var err error
	switch *format {
	case "deb":
		path, err = buildDeb(*payload, *output, *version)
	case "AppImage":
		path, err = buildAppImage(*payload, *output, *version)
	default:
		err = fmt.Errorf("unknown Linux installer format %q", *format)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(path)
}

func buildDeb(payload, output, version string) (string, error) {
	if _, err := semver.StrictNewVersion(version); err != nil {
		return "", fmt.Errorf("release version: %w", err)
	}
	if err := validatePayload(payload); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp("", "helico-deb-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	for _, dir := range []string{"DEBIAN", "usr/lib/helico", "usr/bin", "usr/share/applications", "usr/share/pixmaps", "usr/share/doc/helico"} {
		if err := os.MkdirAll(filepath.Join(stage, dir), 0755); err != nil {
			return "", err
		}
	}
	control := fmt.Sprintf(`Package: helico
Version: %s
Section: devel
Priority: optional
Architecture: amd64
Maintainer: helico contributors
Depends: libgtk-4-1, libwebkitgtk-6.0-4, git, bubblewrap
Description: helico desktop
 Desktop workspace for agent conversations, tasks, and related tools.
`, version)
	if err := os.WriteFile(filepath.Join(stage, "DEBIAN/control"), []byte(control), 0644); err != nil {
		return "", err
	}
	for _, file := range []struct {
		source, target string
		mode           os.FileMode
	}{
		{"build/linux/postinst", "DEBIAN/postinst", 0755},
		{"build/linux/postrm", "DEBIAN/postrm", 0755},
		{"build/linux/launcher", "usr/bin/helico", 0755},
		{"build/linux/dev.helico.desktop", "usr/share/applications/dev.helico.desktop", 0644},
		{"build/linux/helico.png", "usr/share/pixmaps/helico.png", 0644},
		{"LICENSE", "usr/share/doc/helico/copyright", 0644},
	} {
		if err := copyFile(file.source, filepath.Join(stage, file.target), file.mode); err != nil {
			return "", err
		}
	}
	if err := archivePayload(payload, filepath.Join(stage, "usr/lib/helico/payload.tar")); err != nil {
		return "", err
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		return "", err
	}
	name := "helico-" + version + "-linux-amd64.deb"
	artifact, err := filepath.Abs(filepath.Join(output, name))
	if err != nil {
		return "", err
	}
	work, err := os.CreateTemp(output, ".helico-deb-*")
	if err != nil {
		return "", err
	}
	if err := work.Close(); err != nil {
		return "", err
	}
	defer os.Remove(work.Name())
	if err := run("dpkg-deb", "--root-owner-group", "-Zgzip", "-z1", "--build", stage, work.Name()); err != nil {
		return "", err
	}
	if err := os.Chmod(work.Name(), 0644); err != nil {
		return "", err
	}
	return artifact, os.Rename(work.Name(), artifact)
}

func archivePayload(payload, archive string) error {
	return run("tar", "--create", "--file", archive, "--hard-dereference",
		"--owner=0", "--group=0", "--sort=name", "--mtime=@0", "--directory", payload, ".")
}

func validatePayload(payload string) error {
	root := "mcp-runtime/node-v" + protocol.MCPNodeVersion + "/"
	required := []string{"helico"}
	for _, dir := range []string{"", "remote/linux-amd64/", "remote/linux-arm64/"} {
		for _, exe := range []string{"core", "daemon", "helper", "channel-gateway", "mcp"} {
			required = append(required, dir+"helico-"+exe)
		}
		for _, file := range []string{"bin/node", "bin/npm", "bin/npx"} {
			required = append(required, dir+root+file)
		}
	}
	for _, file := range required {
		info, err := os.Stat(filepath.Join(payload, filepath.FromSlash(file)))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Size() == 0 {
			return fmt.Errorf("missing release executable %s", file)
		}
	}
	return nil
}

func copyFile(source, target string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	closeErr := output.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func run(name string, args ...string) error {
	command := exec.Command(name, args...)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
