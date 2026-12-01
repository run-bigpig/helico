package core

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"helico/internal/protocol"
)

const geminiPlanTitle = "Requesting plan approval for: "

var geminiSearchTitle = regexp.MustCompile(`(?s)^Searching the web for: "(.*)"$`)

func geminiTool(update acpToolUpdate) acpToolUpdate {
	registered, _, _ := strings.Cut(update.ToolCallID, "__")
	switch {
	case strings.HasPrefix(registered, "mcp_helico_"):
		update.Name = "helico." + strings.TrimPrefix(registered, "mcp_helico_")
	case strings.HasPrefix(registered, "mcp_"):
		update.Name = registered
	case registered == "exit_plan_mode":
		update.Name = "ExitPlanMode"
	case registered == "google_web_search" || strings.HasPrefix(update.Title, "Searching the web for: "):
		update.Name = "webSearch"
	case registered == "web_fetch" || strings.HasPrefix(update.Title, "Fetching content from: "):
		update.Name = "webFetch"
	}
	if len(update.RawInput) > 0 || update.Title == "" {
		return update
	}
	switch {
	case update.Kind == "execute":
		update.RawInput = encodeJSON(map[string]string{"command": update.Title})
	case len(update.Locations) > 0:
		location := update.Locations[0]
		input := map[string]any{"path": location.Path}
		if location.Line != nil {
			input["line"] = *location.Line
		}
		update.RawInput = encodeJSON(input)
	case strings.HasPrefix(update.Title, "Fetching content from: "):
		update.RawInput = encodeJSON(map[string]string{"url": strings.TrimPrefix(update.Title, "Fetching content from: ")})
	default:
		if matches := geminiSearchTitle.FindStringSubmatch(update.Title); matches != nil {
			update.RawInput = encodeJSON(map[string]string{"query": matches[1]})
		}
	}
	return update
}

func (c *chatDriver) rememberACPPlanText(path, text string) {
	if c.acp.planFiles == nil || len(c.acp.planFiles) >= 32 {
		c.acp.planFiles = make(map[string]string)
		c.acp.resolvedPlans = make(map[string]string)
	}
	text = protocol.ClipText(text, 200_000)
	c.acp.planFiles[acpPlanFileKey(path)] = text
	if resolved := acpResolvedPlanFileKey(path); resolved != "" {
		c.acp.resolvedPlans[resolved] = text
	}
}

func (c *chatDriver) acpPlanText(path string) string {
	key := acpPlanFileKey(path)
	if text, ok := c.acp.planFiles[key]; ok || len(c.acp.resolvedPlans) == 0 {
		return text
	}
	return c.acp.resolvedPlans[acpResolvedPlanFileKey(path)]
}

func acpResolvedPlanFileKey(path string) string {
	if !filepath.IsAbs(path) || !isACPPlanFile(path) || strings.HasPrefix(filepath.VolumeName(path), `\\`) {
		return ""
	}
	resolved, err := dshExistingPath(path)
	if err != nil {
		return ""
	}
	return acpPlanFileKey(resolved)
}

func acpPlanFileKey(path string) string {
	path = filepath.Clean(path)
	// macOS exposes the temporary directories under both names. Use the
	// same key for recorded diffs and approval requests, including on replay.
	if runtime.GOOS == "darwin" && (strings.HasPrefix(path, "/private/var/") || strings.HasPrefix(path, "/private/tmp/")) {
		return strings.TrimPrefix(path, "/private")
	}
	return path
}

func isACPPlanFile(path string) bool {
	return filepath.Base(filepath.Dir(path)) == "plans" && strings.EqualFold(filepath.Ext(path), ".md")
}
