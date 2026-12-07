package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/agents/cli"
	"helico/internal/process"
)

type cliCommand struct {
	Program string
	Args    []string
	Env     map[string]string
}

type cliTarget struct {
	path, canonical, version, channel string
	update                            cliCommand
	latestURL, tagPrefix              string
	display                           string
}

type cliMaintenanceSource struct {
	pkg, brew, latestURL, tagPrefix string
	cask                            bool
	unixRoots, windowsRoots         []string
	nativeArgs, packageArgs         []string
}

var cliMaintenanceSources = map[string]cliMaintenanceSource{
	"claude": {pkg: "@anthropic-ai/claude-code", brew: "claude-code", cask: true,
		unixRoots: []string{".local/share/claude", ".claude/bin"}, nativeArgs: []string{"update"}},
	"codex": {pkg: "@openai/codex", brew: "codex", cask: true,
		unixRoots: []string{".local/share/codex", ".codex/packages/standalone"}, windowsRoots: []string{"AppData/Local/OpenAI/Codex"},
		nativeArgs: []string{"update"}, latestURL: "https://api.github.com/repos/openai/codex/releases/latest", tagPrefix: "rust-v"},
	"cursor": {unixRoots: []string{".local/share/cursor-agent"}, windowsRoots: []string{"AppData/Local/cursor-agent"}, nativeArgs: []string{"update"}},
	"opencode": {pkg: "@opencode/cli", brew: "opencode", unixRoots: []string{".opencode/bin"},
		nativeArgs: []string{"upgrade"}, latestURL: "https://registry.npmjs.org/@opencode/cli/latest"},
	"pi": {pkg: "@earendil-works/pi-coding-agent", packageArgs: []string{"--ignore-scripts"},
		unixRoots: []string{".local/share/pi"}, windowsRoots: []string{"AppData/Local/pi"},
		nativeArgs: []string{"update", "--self"}, latestURL: "https://registry.npmjs.org/@earendil-works/pi-coding-agent/latest"},
	"dsh":      {latestURL: "https://registry.npmjs.org/@deepseek-ai/dsh/latest"},
	"codearts": {unixRoots: []string{".codeartsdoer/installers"}, windowsRoots: []string{".codeartsdoer/installers"}, nativeArgs: []string{"upgrade"}},
	"zcode":    {pkg: "zcode-app-cli"}, "kimi": {pkg: "@moonshot-ai/kimi-code"},
	"gemini": {pkg: "@google/gemini-cli"}, "codebuddy": {pkg: "@tencent-ai/codebuddy-code"},
}

var (
	cliDateVersion = regexp.MustCompile(`\b[0-9]{4}\.[0-9]{2}\.[0-9]{2}(?:-[\w.-]+)?\b`)
	cliDatePrefix  = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}`)
	cliSemVersion  = regexp.MustCompile(`\b[0-9]+\.[0-9]+\.[0-9]+(?:-[\w.-]+)?(?:\+[\w.-]+)?\b`)
	cliDesktopPath = regexp.MustCompile(`/(?:windowsapps|(?:chatgpt|codex)(?: desktop)?/(?:app/)?resources)/`)
	cliANSI        = regexp.MustCompile("\\x1b\\[[0-?]*[ -/]*[@-~]")
)

func parseCLIVersion(text string) string {
	if version := cliDateVersion.FindString(text); version != "" {
		return version
	}
	return cliSemVersion.FindString(text)
}

func compareCLIVersions(left, right string) (int, bool) {
	leftDate, rightDate := cliDatePrefix.FindString(left), cliDatePrefix.FindString(right)
	if leftDate != "" || rightDate != "" {
		if leftDate == "" || rightDate == "" {
			return 0, false
		}
		if left == right {
			return 0, true
		}
		return strings.Compare(leftDate, rightDate), leftDate != rightDate
	}
	a, first := semver.StrictNewVersion(left)
	b, second := semver.StrictNewVersion(right)
	if first != nil || second != nil {
		return 0, false
	}
	return a.Compare(b), true
}

func cliDisplay(program string, args []string) string {
	parts := append([]string{program}, args...)
	for i, part := range parts {
		if strings.ContainsAny(part, " \t\r\n\"'") {
			parts[i] = `"` + part + `"`
		}
	}
	return strings.Join(parts, " ")
}

func cliCanonical(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

func cliInside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func cliDesktop(path string) bool {
	path = strings.ToLower(filepath.ToSlash(path))
	switch runtime.GOOS {
	case "darwin":
		return strings.Contains(path, ".app/contents/")
	case "windows":
		return cliDesktopPath.MatchString(path)
	}
	return false
}

func runCLIProbe(ctx context.Context, home string, command cliCommand, args ...string) string {
	if command.Program == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command.Program, append(slices.Clone(command.Args), args...)...)
	cmd.Dir, cmd.WaitDelay = home, time.Second
	cmd.Env = append(cmd.Environ(), "OPENCODE_DISABLE_AUTOUPDATE=1", "PI_OFFLINE=1")
	for key, value := range command.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	process.HideConsole(cmd)
	// os/exec serializes writes when both streams use the same comparable writer.
	output := &process.LimitedBuffer{Limit: 256 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	if cmd.Run() != nil || output.Overflow {
		return ""
	}
	return strings.TrimSpace(cliANSI.ReplaceAllString(output.String(), ""))
}

func resolveCLITarget(ctx context.Context, home, agent string, environment environmentView) cliTarget {
	index := slices.IndexFunc(environment.Checks, func(check environmentCheck) bool { return check.Tool == agent })
	if index == -1 || environment.Checks[index].Path == nil {
		return cliTarget{}
	}
	path := *environment.Checks[index].Path
	command := planMaintenanceCommand(path, environment.SearchPath)
	if command.Program == "" && agent == "cursor" {
		program, args := cursorExecutable(path)
		command = cliCommand{Program: program, Args: args}
	}
	version := parseCLIVersion(runCLIProbe(ctx, home, command, "--version"))
	base := cliTarget{path: path, canonical: cliCanonical(path), version: version, channel: "unknown"}
	if cliDesktop(path) || cliDesktop(base.canonical) {
		base.channel = "desktop"
		return base
	}
	source := cliMaintenanceSources[agent]
	base.latestURL, base.tagPrefix = source.latestURL, source.tagPrefix
	if base.latestURL == "" && source.pkg != "" {
		base.latestURL = "https://registry.npmjs.org/" + source.pkg + "/latest"
	}
	if source.pkg != "" {
		var proofs []cliTarget
		for _, manager := range []string{"npm", "pnpm", "bun"} {
			if target, ok := provePackageCLI(ctx, home, environment.SearchPath, source, base, command, manager); ok {
				proofs = append(proofs, target)
			}
		}
		if len(proofs) == 1 {
			return proofs[0]
		}
		if len(proofs) > 1 {
			return base
		}
	}
	if source.brew != "" && runtime.GOOS != "windows" {
		if target, ok := proveBrewCLI(ctx, home, environment.SearchPath, source, base); ok {
			return target
		}
	}
	roots := source.unixRoots
	if runtime.GOOS == "windows" {
		roots = source.windowsRoots
	}
	realHome := cliCanonical(home)
	if len(source.nativeArgs) != 0 && slices.ContainsFunc(roots, func(root string) bool {
		return cliInside(base.canonical, filepath.Join(realHome, filepath.FromSlash(root)))
	}) {
		help := runCLIProbe(ctx, home, command, "--help")
		hasAction := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(source.nativeArgs[0]) + `(?:[\s|,]|$)`)
		if hasAction.MatchString(help) {
			command.Args = append(command.Args, source.nativeArgs...)
			base.channel, base.update = "native", command
			base.latestURL, base.tagPrefix = source.latestURL, source.tagPrefix
			base.display = cliDisplay(path, source.nativeArgs)
		}
	}
	return base
}

func provePackageCLI(ctx context.Context, home string, paths []string, source cliMaintenanceSource, base cliTarget, command cliCommand, manager string) (cliTarget, bool) {
	managerCommand := planCLIPackageManager(ctx, home, manager, paths)
	rootArgs, upgradeArgs := []string{"root", "-g"}, []string{"install", "-g"}
	switch manager {
	case "pnpm":
		upgradeArgs = []string{"add", "-g"}
	case "bun":
		rootArgs, upgradeArgs = []string{"pm", "bin", "-g"}, []string{"add", "-g"}
	}
	var root string
	for _, line := range strings.Split(runCLIProbe(ctx, home, managerCommand, rootArgs...), "\n") {
		if line = strings.TrimSpace(line); filepath.IsAbs(line) {
			root = line
			break
		}
	}
	if root == "" {
		return cliTarget{}, false
	}
	if manager == "bun" {
		root = filepath.Join(root, "..", "install", "global", "node_modules")
	}
	root = filepath.Join(root, filepath.FromSlash(source.pkg))
	file, err := os.Open(filepath.Join(root, "package.json"))
	if err != nil {
		return cliTarget{}, false
	}
	defer file.Close()
	var pkg struct {
		Name string
		Bin  json.RawMessage
	}
	if json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&pkg) != nil || pkg.Name != source.pkg {
		return cliTarget{}, false
	}
	var entries map[string]string
	var entry string
	if json.Unmarshal(pkg.Bin, &entry) == nil {
		entries = map[string]string{source.pkg: entry}
	} else if json.Unmarshal(pkg.Bin, &entries) != nil {
		return cliTarget{}, false
	}
	realRoot := cliCanonical(root)
	for _, entry := range entries {
		if entry == "" || filepath.IsAbs(entry) {
			continue
		}
		binary := cliCanonical(filepath.Join(root, filepath.FromSlash(entry)))
		if !cli.Executable(binary) || !cliInside(binary, realRoot) {
			continue
		}
		if binary != base.canonical && binary != cliCanonical(command.Program) &&
			!slices.ContainsFunc(command.Args, func(arg string) bool { return filepath.IsAbs(arg) && cliCanonical(arg) == binary }) {
			continue
		}
		args := append(upgradeArgs, source.pkg+"@latest")
		args = append(args, source.packageArgs...)
		managerCommand.Args = append(managerCommand.Args, args...)
		base.update, base.channel = managerCommand, manager
		base.display = cliDisplay(manager, args)
		base.latestURL = "https://registry.npmjs.org/" + source.pkg + "/latest"
		return base, true
	}
	return cliTarget{}, false
}

func proveBrewCLI(ctx context.Context, home string, paths []string, source cliMaintenanceSource, base cliTarget) (cliTarget, bool) {
	brew := cliCommand{Program: cli.Find("brew", paths)}
	prefixArgs := []string{"--prefix"}
	flag := "--formula"
	if source.cask {
		flag = "--cask"
		prefixArgs = append(prefixArgs, flag)
	}
	prefix := runCLIProbe(ctx, home, brew, append(prefixArgs, source.brew)...)
	if !filepath.IsAbs(prefix) || !cliInside(base.canonical, cliCanonical(prefix)) {
		return cliTarget{}, false
	}
	var info struct {
		Casks    []struct{ Installed json.RawMessage }
		Formulae []struct{ Installed []json.RawMessage }
	}
	var installed bool
	if json.Unmarshal([]byte(runCLIProbe(ctx, home, brew, "info", "--json=v2", flag, source.brew)), &info) == nil {
		if source.cask && len(info.Casks) != 0 {
			value := string(info.Casks[0].Installed)
			installed = value != "" && value != "null" && value != `""`
		} else if !source.cask && len(info.Formulae) != 0 {
			installed = len(info.Formulae[0].Installed) != 0
		}
	}
	if !installed {
		return cliTarget{}, false
	}
	brew.Args = []string{"upgrade", flag, source.brew}
	base.update, base.channel, base.display = brew, "homebrew", cliDisplay("brew", brew.Args)
	base.latestURL = "https://formulae.brew.sh/api/" + strings.TrimPrefix(flag, "--") + "/" + source.brew + ".json"
	return base, true
}

func cliLatestVersion(parent context.Context, client *http.Client, target cliTarget) (string, error) {
	if target.latestURL == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.latestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "helico-CLI-Maintenance")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("agent-cli-network")
	}
	var result struct {
		Version  string
		Tag      string `json:"tag_name"`
		Versions struct{ Stable string }
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return "", err
	}
	prefix := target.tagPrefix
	if prefix == "" {
		prefix = "v"
	}
	for _, raw := range []string{result.Version, result.Versions.Stable, strings.TrimPrefix(result.Tag, prefix)} {
		if version := parseCLIVersion(raw); version != "" {
			return version, nil
		}
	}
	return "", errors.New("agent-cli-network")
}
