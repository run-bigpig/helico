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

	"github.com/run-bigpig/helico-plugins/packaging"
)

const pluginModule = "github.com/run-bigpig/helico-plugins"

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func main() {
	goos := flag.String("goos", runtime.GOOS, "target GOOS")
	goarch := flag.String("goarch", runtime.GOARCH, "target GOARCH")
	output := flag.String("out", "bin/plugins", "output directory")
	source := flag.String("source", "", "local checkout of "+pluginModule)
	flag.Parse()
	if (*goos != "linux" && *goos != "windows" && *goos != "darwin") ||
		(*goarch != "amd64" && *goarch != "arm64") {
		log.Fatal("unsupported native plugin target")
	}
	if flag.NArg() != 1 || !pluginName.MatchString(flag.Arg(0)) {
		log.Fatal("usage: plugin-package [-goos OS] [-goarch ARCH] [-out DIR] [-source DIR] plugin")
	}
	sourceDir, err := pluginSource(*source)
	if err != nil {
		log.Fatal(err)
	}
	filename, err := packaging.Build(packaging.Options{
		Source: sourceDir, Name: flag.Arg(0), GOOS: *goos, GOARCH: *goarch, Output: *output,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(filename)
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
