package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/agents/cli"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

var geminiRelease = regexp.MustCompile(`\b\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`)
var minimumGemini = semver.New(0, 66, 0, "", "")

func geminiCompatible(value string) bool {
	version, err := semver.StrictNewVersion(value)
	return err == nil && !version.LessThan(minimumGemini)
}

func geminiConfigDir(home string) string {
	if configured := os.Getenv("GEMINI_CLI_HOME"); configured != "" {
		home = configured
	}
	return filepath.Join(home, ".gemini")
}

func geminiAuthType(dir string) string {
	var settings struct {
		Security struct{ Auth struct{ SelectedType string } }
	}
	_ = json.Unmarshal(privatejson.Read(filepath.Join(dir, "settings.json")), &settings)
	return settings.Security.Auth.SelectedType
}

func geminiSignedIn(home string) bool {
	dir := geminiConfigDir(home)
	return geminiSignedInWithAuth(dir, geminiAuthType(dir))
}

func geminiSignedInWithAuth(dir, auth string) bool {
	switch auth {
	case "oauth-personal":
		info, err := os.Stat(filepath.Join(dir, "oauth_creds.json"))
		return err == nil && info.Mode().IsRegular()
	case "vertex-ai":
		return true
	default:
		return strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" || strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != ""
	}
}

func probeGeminiVersion(ctx context.Context, program string, args []string) cli.Check {
	if program == "" {
		return cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
	}
	cli, printed := cli.RunVersion(ctx, program, "", nil, 10*time.Second, args...)
	cli.Version = optionalText(geminiRelease.FindString(printed))
	return cli
}

func geminiCommand(launcher string, paths []string) (string, []string) {
	return cli.ExternalNode(launcher, paths, filepath.Join("@google", "gemini-cli", "bundle", "gemini.js"))
}

func probeGeminiEnvironment(ctx context.Context, paths []string, home string, check environmentCheck, agent detectedAgent) (environmentCheck, detectedAgent) {
	launcher := cli.Find("gemini", paths)
	if launcher == "" {
		return check, agent
	}
	program, args := geminiCommand(launcher, paths)
	cli := probeGeminiVersion(ctx, program, args)
	signedIn := geminiSignedIn(home)
	check.Path, check.Version, check.SignedIn, check.Status = &launcher, cli.Version, &signedIn, "ok"
	if cli.Version == nil {
		check.Status, check.Problem = "unknown", "probe-failed"
	} else if !geminiCompatible(*cli.Version) {
		check.Status, check.Problem = "unknown", "incompatible-version"
	}
	agent.CLICheck = &cli
	agent.Locations = []agentLocation{{Source: "cli", Path: launcher}}
	return check, agent
}

func requireGemini(ctx context.Context) (string, []string, error) {
	paths := filepath.SplitList(os.Getenv("PATH"))
	launcher := cli.Find("gemini", paths)
	if launcher == "" {
		return "", nil, protocol.Reject("gemini-cli-missing", "未找到 Gemini CLI，请安装后重新检测")
	}
	program, args := geminiCommand(launcher, paths)
	version := probeGeminiVersion(ctx, program, args).Version
	if version == nil || !geminiCompatible(*version) {
		return "", nil, protocol.Reject("gemini-upgrade-required", "请升级到 Gemini CLI 0.66.0 以上版本")
	}
	return program, args, nil
}
