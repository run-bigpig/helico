package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/run-bigpig/helico-plugins/packaging"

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
		options := packaging.Options{Source: sourceDir, Name: name, GOOS: *goos, GOARCH: *goarch, Output: *output}
		if *bundled {
			destination := plugins.BundledPackage(*output, "helico."+name)
			options.Output, options.ArchiveName = filepath.Dir(destination), filepath.Base(destination)
		}
		filename, err := packaging.Build(options)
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
