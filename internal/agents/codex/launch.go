package codex

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var codexChannelVersion = regexp.MustCompile(`^codex-cli (\d+)\.(\d+)\.(\d+)(?:\s|$)`)

var codexChannelDisabled = strings.Fields("shell_tool unified_exec shell_snapshot apps plugins remote_plugin hooks " +
	"multi_agent multi_agent_v2 browser_use computer_use image_generation view_image memories skill_search skill_mcp_dependency_install " +
	"goals code_mode code_mode_host sleep_tool tool_suggest recommended_plugins request_permissions_tool")

// AppServerArgs returns the process arguments with the selected MCP overrides.
func AppServerArgs(configs []string) []string {
	args := []string{"app-server"}
	if len(configs) == 0 {
		return args
	}
	args = append(args, "-c", configs[0],
		"-c", `mcp_servers.cua_repl={command="/usr/bin/true",enabled=false}`)
	for _, config := range configs[1:] {
		args = append(args, "-c", config)
	}
	return args
}

// MCPConfig formats a Codex configuration override for a stdio MCP server.
func MCPConfig(name, command string, args []string) string {
	program, _ := json.Marshal(command)
	arguments, _ := json.Marshal(args)
	return fmt.Sprintf("mcp_servers.%s={command=%s,args=%s}", name, program, arguments)
}

// ChannelArgs builds the locked-down App Server launch arguments for a channel.
func ChannelArgs(binary string, options, tools []string) []string {
	program, _ := json.Marshal(binary)
	arguments, _ := json.Marshal(options)
	enabled, _ := json.Marshal(tools)
	server := fmt.Sprintf("mcp_servers.helico={command=%s,args=%s,enabled_tools=%s}", program, arguments, enabled)
	args := []string{"app-server", "--strict-config"}
	for _, feature := range codexChannelDisabled {
		args = append(args, "-c", "features."+feature+"=false")
	}
	args = append(args,
		"-c", "features.skip_host_skill_discovery=true",
		"-c", `web_search="disabled"`,
		"-c", "project_doc_max_bytes=0",
		"-c", `cli_auth_credentials_store="file"`,
		"-c", `approval_policy="never"`,
		"-c", `sandbox_mode="read-only"`,
		"-c", `developer_instructions=""`,
		"-c", server,
	)

	return args
}

// SupportsChannelVersion reports whether the CLI supports the channel launch restrictions.
func SupportsChannelVersion(version string) bool {
	parts := codexChannelVersion.FindStringSubmatch(strings.TrimSpace(version))
	if parts == nil {
		return false
	}
	major, _ := strconv.Atoi(parts[1])
	minor, _ := strconv.Atoi(parts[2])
	patch, _ := strconv.Atoi(parts[3])
	return major != 0 || minor > 160 || minor == 160 && patch >= 1
}
