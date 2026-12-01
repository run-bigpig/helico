package core

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"helico/internal/agents/cli"
)

const maintenanceDP0 = `(?:%~dp0|%dp0%)\\?`
const maintenanceNodeEXE = `"` + maintenanceDP0 + `node\.exe"`
const maintenanceFindDP0 = `GOTO start\n:find_dp0\nSET dp0=%~dp0\nEXIT /b\n:start\nSETLOCAL\nCALL :find_dp0\n`

const npmWindowsBootstrap = `:: Created by npm, please don't edit manually.
@ECHO OFF
SETLOCAL
SET "NODE_EXE=%~dp0\node.exe"
IF NOT EXIST "%NODE_EXE%" (
SET "NODE_EXE=node"
)
SET "NPM_PREFIX_JS=%~dp0\node_modules\npm\bin\npm-prefix.js"
SET "NPM_CLI_JS=%~dp0\node_modules\npm\bin\npm-cli.js"
FOR /F "delims=" %%F IN ('CALL "%NODE_EXE%" "%NPM_PREFIX_JS%"') DO (
SET "NPM_PREFIX_NPM_CLI_JS=%%F\node_modules\npm\bin\npm-cli.js"
)
IF EXIST "%NPM_PREFIX_NPM_CLI_JS%" (
SET "NPM_CLI_JS=%NPM_PREFIX_NPM_CLI_JS%"
)
"%NODE_EXE%" "%NPM_CLI_JS%" %*`

// Recognize the complete npm and pnpm generators accepted by helico's command launcher.
var maintenanceShims = []struct {
	pattern *regexp.Regexp
	node    bool
}{
	{regexp.MustCompile(`(?i)^@echo off\n` + maintenanceFindDP0 + `IF EXIST ` + maintenanceNodeEXE + ` \(\nSET "_prog=` + maintenanceDP0 + `node\.exe"\n\) ELSE \(\nSET "_prog=node"\nSET PATHEXT=%PATHEXT:;\.JS;=;%\n\)\nendLocal & goto #_undefined_# 2>NUL \|\| title %COMSPEC% & "%_prog%" +"` + maintenanceDP0 + `(?P<script>[^"\r\n]+)" +%\*$`), true},
	{regexp.MustCompile(`(?i)^(?:@SETLOCAL\n)?(?:@IF NOT DEFINED NODE_PATH \(\n@SET "NODE_PATH=(?P<nodePath>[^"\r\n]*)"\n\) ELSE \(\n@SET "NODE_PATH=(?P<nodePathElse>[^"\r\n]*)"\n\)\n)?@?IF EXIST ` + maintenanceNodeEXE + ` \(\n` + maintenanceNodeEXE + ` +"` + maintenanceDP0 + `(?P<script>[^"\r\n]+)" +%\*\n\) ELSE \(\n(?:@?SETLOCAL\n)?@?SET PATHEXT=%PATHEXT:;\.JS;=;%\nnode +"` + maintenanceDP0 + `(?P<scriptElse>[^"\r\n]+)" +%\*\n\)$`), true},
	{regexp.MustCompile(`(?i)^@echo off\n(?:` + maintenanceFindDP0 + `)?"` + maintenanceDP0 + `(?P<target>[^"\r\n]+)" +%\*$`), false},
	{regexp.MustCompile(`(?i)^(?:@SETLOCAL\n)?@?"(?:%~dp0|%dp0%)\\?(?P<target>[^"\r\n]+)" +%\*$`), false},
}

func planMaintenanceCommand(path string, paths []string) cliCommand {
	if path == "" || !filepath.IsAbs(path) || !cli.Executable(path) {
		return cliCommand{}
	}
	if runtime.GOOS != "windows" {
		return cliCommand{Program: path}
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".exe", ".com":
		return cliCommand{Program: path}
	case ".cmd", ".bat":
		return maintenanceWindowsShim(path, paths)
	default:
		return cliCommand{}
	}
}

func maintenanceWindowsShim(path string, paths []string) cliCommand {
	contents := maintenanceShimContents(path)
	if contents == "" {
		return cliCommand{}
	}
	return parseMaintenanceWindowsShim(path, contents, paths)
}

func maintenanceShimContents(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil || len(data) > 64<<10 {
		return ""
	}
	lines := []string{}
	for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		if line := strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func parseMaintenanceWindowsShim(path, contents string, paths []string) cliCommand {
	for _, shape := range maintenanceShims {
		match := shape.pattern.FindStringSubmatch(contents)
		if match == nil {
			continue
		}
		group := func(name string) string {
			if index := shape.pattern.SubexpIndex(name); index != -1 {
				return match[index]
			}
			return ""
		}
		entry := group("target")
		if shape.node {
			entry = group("script")
			if other := group("scriptElse"); other != "" && entry != other {
				return cliCommand{}
			}
		}
		if entry == "" || strings.ContainsAny(entry, "%^&|<>\":\r\n") || filepath.IsAbs(entry) || strings.HasPrefix(entry, `\`) {
			return cliCommand{}
		}
		dir := filepath.Dir(path)
		target := filepath.Join(dir, entry)
		if !cli.Executable(target) {
			return cliCommand{}
		}
		if !shape.node {
			if ext := strings.ToLower(filepath.Ext(target)); ext == ".exe" || ext == ".com" {
				return cliCommand{Program: target}
			}
			return cliCommand{}
		}
		node := maintenanceShimNode(dir, paths)
		if node == "" {
			return cliCommand{}
		}
		command := cliCommand{Program: node, Args: []string{target}}
		if search, inherited := group("nodePath"), group("nodePathElse"); search != "" || inherited != "" {
			if strings.Contains(search, "%") || inherited != search+";%NODE_PATH%" {
				return cliCommand{}
			}
			if search != "" {
				if existing := os.Getenv("NODE_PATH"); existing != "" {
					search += ";" + existing
				}
				command.Env = map[string]string{"NODE_PATH": search}
			}
		}
		return command
	}
	return cliCommand{}
}

func maintenanceShimNode(dir string, paths []string) string {
	if local := filepath.Join(dir, "node.exe"); cli.Executable(local) {
		return local
	}
	extensions := os.Getenv("PATHEXT")
	if extensions == "" {
		extensions = ".COM;.EXE;.BAT;.CMD"
	}
	for _, path := range paths {
		path = strings.Trim(strings.TrimSpace(path), `"`)
		if !filepath.IsAbs(path) {
			continue
		}
		for _, extension := range strings.Split(extensions, ";") {
			extension = strings.TrimSpace(extension)
			if !strings.HasPrefix(extension, ".") {
				continue
			}
			if candidate := filepath.Join(path, "node"+extension); cli.Executable(candidate) {
				if strings.EqualFold(extension, ".exe") {
					return candidate
				}
				return ""
			}
		}
	}
	return ""
}

func planCLIPackageManager(ctx context.Context, home, manager string, paths []string) cliCommand {
	path := cli.Find(manager, paths)
	command := planMaintenanceCommand(path, paths)
	if command.Program != "" || runtime.GOOS != "windows" || manager != "npm" ||
		!filepath.IsAbs(path) || !strings.EqualFold(maintenanceShimContents(path), npmWindowsBootstrap) {
		return command
	}
	dir := filepath.Dir(path)
	node := maintenanceShimNode(dir, paths)
	bin := filepath.Join("node_modules", "npm", "bin")
	prefixScript := filepath.Join(dir, bin, "npm-prefix.js")
	entry := filepath.Join(dir, bin, "npm-cli.js")
	if node == "" || !cli.Executable(prefixScript) {
		return cliCommand{}
	}
	for _, line := range strings.Split(runCLIProbe(ctx, home, cliCommand{Program: node, Args: []string{prefixScript}}), "\n") {
		if prefix := strings.TrimSpace(line); filepath.IsAbs(prefix) {
			if preferred := filepath.Join(prefix, bin, "npm-cli.js"); cli.Executable(preferred) {
				entry = preferred
			}
			break
		}
	}
	if !cli.Executable(entry) {
		return cliCommand{}
	}
	return cliCommand{Program: node, Args: []string{entry}}
}
