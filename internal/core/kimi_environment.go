package core

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/agents/cli"
	"helico/internal/agents/kimi"
	"helico/internal/protocol"
)

var minimumKimi = semver.New(2, 3, 2, "", "")

func findKimi(ctx context.Context, paths []string) (string, string, []string, cli.Check) {
	launcher := cli.Find("kimi", paths)
	if launcher == "" {
		return "", "", nil, cli.Check{}
	}
	program, args := cli.ExternalNode(launcher, paths, filepath.Join("@moonshot-ai", "kimi-code", "dist", "main.mjs"))
	if program == "" {
		return launcher, "", nil, cli.Check{Status: "unverified", Reason: optionalText("probe-failed")}
	}
	check, printed := cli.RunVersion(ctx, program, "", nil, 10*time.Second, args...)
	check.Version = optionalText(cli.ParseVersion(printed))
	return launcher, program, args, check
}

func kimiCompatible(version *string) bool {
	if version == nil {
		return false
	}
	parsed, err := semver.StrictNewVersion(*version)
	return err == nil && !parsed.LessThan(minimumKimi)
}

func probeKimiEnvironment(ctx context.Context, paths []string, home string, check environmentCheck, agent detectedAgent) (environmentCheck, detectedAgent) {
	launcher, _, _, cli := findKimi(ctx, paths)
	if launcher == "" {
		return check, agent
	}
	check.Path, check.Version, check.Status = &launcher, cli.Version, "ok"
	if cli.Version == nil {
		check.Status, check.Problem = "unknown", "probe-failed"
	} else if !kimiCompatible(cli.Version) {
		check.Status, check.Problem = "unknown", "incompatible-version"
	} else {
		check.setAuth(kimi.AuthStatus(home))
	}
	agent.CLICheck = &cli
	agent.Locations = []agentLocation{{Source: "cli", Path: launcher}}
	return check, agent
}

func requireKimi(ctx context.Context) (string, []string, error) {
	launcher, program, args, version := findKimi(ctx, filepath.SplitList(os.Getenv("PATH")))
	if launcher == "" {
		return "", nil, protocol.Reject("kimi-cli-missing", "未找到 Kimi Code，请安装后重新检测")
	}
	if !kimiCompatible(version.Version) {
		return "", nil, protocol.Reject("kimi-upgrade-required", "请升级到 Node.js 版 Kimi Code CLI 2.3.2 以上版本")
	}
	return program, args, nil
}
