package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

func claudeInputDiffs(name string, input map[string]json.RawMessage) []chatDiff {
	path := claudeField(input, "file_path")
	if path == "" {
		return []chatDiff{}
	}
	var patch, change string
	switch name {
	case "Write":
		change = "add"
		patch = strings.Join(claudeDiffLines(claudeField(input, "content"), "+"), "\n")
	case "Edit":
		change = "update"
		patch = claudeEditPatch(input)
	case "MultiEdit":
		var edits []map[string]json.RawMessage
		if json.Unmarshal(input["edits"], &edits) != nil {
			return []chatDiff{}
		}
		change = "update"
		patches := make([]string, 0, len(edits))
		for _, edit := range edits {
			patches = append(patches, claudeEditPatch(edit))
		}
		patch = strings.Join(patches, "\n")
	default:
		return []chatDiff{}
	}
	return []chatDiff{{Path: path, Change: change, Patch: clipClaudeText(patch, 50_000)}}
}

func claudeEditPatch(input map[string]json.RawMessage) string {
	lines := []string{"@@"}
	lines = append(lines, claudeDiffLines(claudeField(input, "old_string"), "-")...)
	lines = append(lines, claudeDiffLines(claudeField(input, "new_string"), "+")...)
	return strings.Join(lines, "\n")
}

func claudeDiffLines(text, prefix string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return lines
}

func claudeResultDiffs(previous []chatDiff, raw json.RawMessage) []chatDiff {
	if len(previous) == 0 {
		return previous
	}
	var edits struct {
		Type            string
		StructuredPatch []struct {
			OldStart, OldLines, NewStart, NewLines int
			Lines                                  []string
		}
	}
	if json.Unmarshal(raw, &edits) != nil || len(edits.StructuredPatch) == 0 {
		return previous
	}
	hunks := make([]string, 0, len(edits.StructuredPatch))
	for _, hunk := range edits.StructuredPatch {
		hunks = append(hunks, fmt.Sprintf("@@ -%d,%d +%d,%d @@\n%s",
			hunk.OldStart, hunk.OldLines, hunk.NewStart, hunk.NewLines, strings.Join(hunk.Lines, "\n")))
	}
	change := "update"
	if edits.Type == "create" {
		change = "add"
	}
	return []chatDiff{{Path: previous[0].Path, Change: change, Patch: clipClaudeText(strings.Join(hunks, "\n"), 50_000)}}
}

func clipClaudeText(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	return strings.ToValidUTF8(text[:maxBytes], "") + "…"
}
