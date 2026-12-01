package core

import (
	"encoding/json"
	"maps"
	"strings"

	"helico/internal/protocol"
)

type cursorChild struct {
	card       string
	text, last string
	calls      map[string]struct{}
}

func (c *chatDriver) spawnCursorChild(session, tool string) {
	if c.turnRef == "" || session == "" || tool == "" {
		return
	}
	if c.acp.cursorChildren == nil {
		c.acp.cursorChildren = make(map[string]*cursorChild)
		c.acp.cursorChildTools = make(map[string]acpToolUpdate)
	}
	c.acp.cursorChildren[session] = &cursorChild{card: "tool:" + tool, calls: make(map[string]struct{})}
}

func (c *chatDriver) updateCursorChild(session, kind, spawned string, update acpToolUpdate, at int64) []chatItem {
	child := c.acp.cursorChildren[session]
	if c.turnRef == "" || child == nil {
		return nil
	}
	switch kind {
	case "agent_message_chunk":
		var part acpContent
		if len(child.text) < 20_000 && json.Unmarshal(update.Content, &part) == nil && part.Type == "text" {
			child.text = protocol.ClipText(child.text+part.Text, 20_000)
		}
	case "subagent_spawned":
		if tool, found := strings.CutPrefix(child.card, "tool:"); found {
			c.spawnCursorChild(spawned, tool)
		}
	case "tool_call":
		if update.ToolCallID != "" {
			if _, duplicate := child.calls[update.ToolCallID]; duplicate {
				return nil
			}
			child.calls[update.ToolCallID] = struct{}{}
			c.acp.cursorChildTools[update.ToolCallID] = cursorTool(update)
		}
		if strings.TrimSpace(child.text) != "" {
			child.last, child.text = child.text, ""
		}
		if card := maps.Clone(c.items[child.card]); card != nil {
			metrics := cursorTaskMetrics(card)
			metrics["tools"]++
			card["metrics"] = metrics
			return []chatItem{c.put(child.card, at, card)}
		}
	}
	return nil
}

func (c *chatDriver) reportCursorChild(child *cursorChild, interrupted bool, at int64) []chatItem {
	if child == nil {
		return nil
	}
	card := maps.Clone(c.items[child.card])
	if card == nil || interrupted && card["status"] != "running" {
		return nil
	}
	report := strings.TrimSpace(child.text)
	if report == "" {
		report = strings.TrimSpace(child.last)
	}
	if report == "" && !interrupted {
		return nil
	}
	if report != "" {
		card["output"] = report
	}
	if interrupted {
		card["status"] = "interrupted"
	}
	return []chatItem{c.put(child.card, at, card)}
}

func (c *chatDriver) interruptCursorChildren(at int64) []chatItem {
	var items []chatItem
	for _, child := range c.acp.cursorChildren {
		items = append(items, c.reportCursorChild(child, true, at)...)
	}
	return items
}

func cursorTaskMetrics(card chatItem) map[string]int64 {
	if metrics, ok := card["metrics"].(map[string]int64); ok {
		return maps.Clone(metrics)
	}
	return map[string]int64{"tools": 0, "tokens": 0, "durationMs": 0}
}

func applyCursorTask(card chatItem, update acpToolUpdate, oldInput, oldOutput any) {
	var input struct{ Description string }
	if json.Unmarshal(update.RawInput, &input) == nil && input.Description != "" {
		card["title"] = input.Description
	}
	if text, ok := oldInput.(string); ok && text != "" && text != "{}" {
		card["input"] = oldInput
	}
	var output struct{ DurationMs *int64 }
	if json.Unmarshal(update.RawOutput, &output) == nil && output.DurationMs != nil {
		metrics := cursorTaskMetrics(card)
		metrics["durationMs"] = *output.DurationMs
		card["metrics"], card["output"] = metrics, oldOutput
	}
}

func (c *chatDriver) cursorApprovalText(session string, tool acpToolUpdate, name, title string) (string, string, *string) {
	childTool, found := c.acp.cursorChildTools[tool.ToolCallID]
	var blocks []struct {
		Type    string
		Content acpContent
	}
	_ = json.Unmarshal(tool.Content, &blocks)
	var reason string
	for _, block := range blocks {
		if block.Type == "content" && block.Content.Type == "text" && !strings.HasPrefix(strings.TrimSpace(block.Content.Text), "```") {
			reason = block.Content.Text
			break
		}
	}
	if found || c.acp.cursorChildren[session] != nil {
		if tool.Title == "" && childTool.Title != "" {
			title = strings.Trim(childTool.Title, "`")
		}
		if tool.Kind == "" && tool.Name == "" && found {
			name = childTool.toolName()
		}
		if reason == "" {
			return name, title, optionalText("子 Agent 的请求")
		}
		return name, title, optionalText("子 Agent 的请求：" + protocol.ClipText(reason, 20_000))
	}
	if len(tool.RawInput) != 0 {
		reason = string(tool.RawInput)
	}
	return name, title, optionalText(protocol.ClipText(reason, 20_000))
}
