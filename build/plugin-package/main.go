package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"helico/internal/plugins"
)

const pluginModule = "github.com/run-bigpig/helico-plugins"

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func main() {
	goos := flag.String("goos", runtime.GOOS, "target GOOS")
	goarch := flag.String("goarch", runtime.GOARCH, "target GOARCH")
	output := flag.String("out", "bin/plugins", "output directory")
	source := flag.String("source", "", "local checkout of "+pluginModule)
	bundled := flag.Bool("bundled", false, "build the recommendation catalog under the target payload")
	flag.Parse()
	if (*goos != "linux" && *goos != "windows" && *goos != "darwin") ||
		(*goarch != "amd64" && *goarch != "arm64") {
		log.Fatal("unsupported native plugin target")
	}
	names := flag.Args()
	if *bundled {
		if len(names) != 0 {
			log.Fatal("bundled mode builds the entire recommendation catalog")
		}
		catalog, err := plugins.Recommendations()
		if err != nil {
			log.Fatal(err)
		}
		for _, entry := range catalog {
			name, found := strings.CutPrefix(entry.ID, "helico.")
			if !found || !pluginName.MatchString(name) {
				log.Fatalf("invalid recommended plugin ID %q", entry.ID)
			}
			names = append(names, name)
		}
	} else if len(names) != 1 || !pluginName.MatchString(names[0]) {
		log.Fatal("usage: plugin-package [-goos OS] [-goarch ARCH] [-out DIR] [-source DIR] (-bundled | plugin)")
	}
	sourceDir, err := pluginSource(*source)
	if err != nil {
		log.Fatal(err)
	}
	generated := make(map[string]bool, len(names))
	for _, name := range names {
		filename, err := build(sourceDir, name, *goos, *goarch, *output, *bundled)
		if err != nil {
			log.Fatal(err)
		}
		generated[filepath.Base(filename)] = true
		fmt.Println(filename)
	}
	if *bundled {
		if err := removeObsoleteBundles(filepath.Join(*output, plugins.BundledDirectory), generated); err != nil {
			log.Fatal(err)
		}
	}
}

func removeObsoleteBundles(directory string, generated map[string]bool) error {
	files, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Type().IsRegular() && strings.HasSuffix(file.Name(), ".zip") && !generated[file.Name()] {
			if err := os.Remove(filepath.Join(directory, file.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func pluginSource(local string) (string, error) {
	if local != "" {
		return filepath.Abs(local)
	}
	command := exec.Command("go", "mod", "download", "-json", pluginModule)
	command.Stderr = os.Stderr
	raw, err := command.Output()
	var result struct{ Dir, Error string }
	if decodeErr := json.Unmarshal(raw, &result); decodeErr != nil || result.Dir == "" || err != nil {
		if result.Error != "" {
			return "", fmt.Errorf("download %s: %s", pluginModule, result.Error)
		}
		return "", fmt.Errorf("download %s: %w", pluginModule, errors.Join(err, decodeErr, fs.ErrNotExist))
	}
	return result.Dir, nil
}

func build(source, name, goos, goarch, output string, bundled bool) (string, error) {
	relative := filepath.Join("plugins", name)
	dir := filepath.Join(source, relative)
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return "", err
	}
	var entry struct {
		ID, Version string
		Entry       struct {
			Runtime string `json:"runtime"`
			Main    string `json:"main"`
		}
		Contributes struct {
			Pages []struct{ Entry string }
		}
	}
	if err := json.Unmarshal(manifest, &entry); err != nil {
		return "", err
	}
	if entry.ID != "helico."+name || !pluginName.MatchString(entry.Entry.Main) ||
		entry.Entry.Runtime != "go" || !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$`).MatchString(entry.Version) {
		return "", errors.New("invalid first-party Go plugin manifest")
	}
	if goos == "windows" {
		entry.Entry.Main += ".exe"
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &fields); err != nil {
		return "", err
	}
	fields["entry"], err = json.Marshal(entry.Entry)
	if err != nil {
		return "", err
	}
	manifest, err = json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp("", "helico-plugin-"+name+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	command := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", filepath.Join(stage, entry.Entry.Main), "./"+filepath.ToSlash(relative))
	command.Dir = source
	command.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), append(manifest, '\n'), 0600); err != nil {
		return "", err
	}
	license, err := os.ReadFile(filepath.Join(dir, "LICENSE"))
	if errors.Is(err, os.ErrNotExist) {
		license, err = os.ReadFile(filepath.Join(source, "LICENSE"))
	}
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "LICENSE"), license, 0600); err != nil {
		return "", err
	}
	for _, page := range entry.Contributes.Pages {
		folder := path.Dir(page.Entry)
		if folder == "." || !fs.ValidPath(folder) || strings.ContainsAny(folder, "\\:") {
			return "", errors.New("invalid plugin page folder")
		}
		target := filepath.Join(stage, filepath.FromSlash(folder))
		if err := os.CopyFS(target, os.DirFS(filepath.Join(dir, filepath.FromSlash(folder)))); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	filename := filepath.Join(output, fmt.Sprintf("%s-%s-%s-%s.zip", entry.ID, entry.Version, goos, goarch))
	if bundled {
		filename = plugins.BundledPackage(output, entry.ID)
	}
	if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
		return "", err
	}
	zipFile, err := os.CreateTemp(filepath.Dir(filename), ".plugin-*.zip")
	if err != nil {
		return "", err
	}
	defer os.Remove(zipFile.Name())
	writer := zip.NewWriter(zipFile)
	total, files := int64(0), 0
	err = fs.WalkDir(os.DirFS(stage), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		files++
		if !info.Mode().IsRegular() || total > 32*1024*1024 || files > 2048 {
			return errors.New("native plugin exceeds package limits or contains a special file")
		}
		input, err := os.Open(filepath.Join(stage, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		defer input.Close()
		target, err := writer.Create(name)
		if err != nil {
			return err
		}
		_, err = io.Copy(target, input)
		return err
	})
	if err := errors.Join(err, writer.Close(), zipFile.Close()); err != nil {
		return "", err
	}
	if err := os.Chmod(zipFile.Name(), 0644); err != nil {
		return "", err
	}
	return filename, os.Rename(zipFile.Name(), filename)
}
