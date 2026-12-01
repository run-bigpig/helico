package core

import (
	"encoding/json"
	"regexp"
	"strings"

	"helico/internal/protocol"
)

var codeArtsModes = map[string]string{
	"ask": "build", "acceptEdits": "helico-auto", "plan": "helico-plan", "readOnly": "helico-readonly", "bypass": "helico-bypass",
}

func acpVendorModes(agent string) map[string]string {
	switch agent {
	case "codearts":
		return codeArtsModes
	case "gemini":
		return geminiModes
	case "kimi":
		return kimiModes
	case "codebuddy":
		return claudeModes
	case "antigravity":
		return antigravityModes
	case "cursor":
		return cursorModes
	default:
		return openCodeModes
	}
}

var codeArtsToolID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

func codeArtsToolName(title string) string {
	switch title {
	case "bash", "edit", "write", "patch", "apply_patch", "read", "list", "grep", "glob", "webfetch":
		return ""
	}
	if !codeArtsToolID.MatchString(title) {
		return ""
	}
	return title
}

func (c *chatDriver) applyACPToolContent(item chatItem, update acpToolUpdate) {
	var blocks []struct {
		Type, Path string
		OldText    *string
		NewText    string
		Content    acpContent
	}
	if json.Unmarshal(update.Content, &blocks) == nil {
		var text []string
		var changes []chatDiff
		for _, block := range blocks {
			switch {
			case block.Type == "content" && block.Content.Type == "text":
				text = append(text, block.Content.Text)
			case block.Type == "diff" && block.Path != "":
				change := "add"
				lines := []string{"--- " + block.Path, "+++ " + block.Path, "@@"}
				if block.OldText != nil {
					change = "update"
					lines = append(lines, claudeDiffLines(*block.OldText, "-")...)
				}
				lines = append(lines, claudeDiffLines(block.NewText, "+")...)
				changes = append(changes, chatDiff{Path: block.Path, Change: change, Patch: protocol.ClipText(strings.Join(lines, "\n"), 50_000)})
				if (c.agent == "gemini" || c.agent == "codebuddy") && isACPPlanFile(block.Path) {
					if c.acp.planWrites == nil {
						c.acp.planWrites = make(map[string]struct{ Path, Text string })
					}
					c.acp.planWrites[update.ToolCallID] = struct{ Path, Text string }{block.Path, protocol.ClipText(block.NewText, 200_000)}
				}
			}
		}
		if output := strings.Join(text, "\n"); output != "" {
			item["output"] = protocol.ClipText(output, 20_000)
		}
		if len(changes) != 0 {
			item["diffs"] = changes
		}
	}
	if update.Status == "completed" {
		if plan, found := c.acp.planWrites[update.ToolCallID]; found {
			c.rememberACPPlanText(plan.Path, plan.Text)
		}
	}
	if update.Status == "completed" || update.Status == "failed" {
		delete(c.acp.planWrites, update.ToolCallID)
	}
	if item["name"] == "commandExecution" && (update.Status == "completed" || update.Status == "failed") {
		var result struct {
			ExitCode *int
			Metadata struct{ Exit *int }
		}
		_ = json.Unmarshal(update.RawOutput, &result)
		status := "completed"
		if update.Status == "failed" {
			status = "failed"
		}
		execution := map[string]any{"status": status, "exitCode": nil}
		if result.ExitCode != nil {
			execution["exitCode"] = *result.ExitCode
		} else if result.Metadata.Exit != nil {
			execution["exitCode"] = *result.Metadata.Exit
		}
		item["execution"] = execution
	}
}
