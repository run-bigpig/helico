package core

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"

	"github.com/google/uuid"

	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/protocol"
)

const (
	codexListTerminals = "thread/backgroundTerminals/list"
	codexStopTerminal  = "thread/backgroundTerminals/terminate"
)

type codexBackground struct {
	processes map[string]string // chat item ID to Codex process ID
	stops     map[string]string // request ID to chat item ID
	running   map[string]bool
	listed    map[string]bool
	listing   string
}

type codexTerminalList struct {
	Data []struct {
		ItemID    string `json:"itemId"`
		ProcessID string `json:"processId"`
	} `json:"data"`
}

func (c *chatDriver) backgroundCount() int {
	if c.claude != nil {
		return len(c.claude.background)
	}
	return len(c.codexBackground.running)
}

func (c *chatDriver) codexBackgroundActivity(at int64) []chatItem {
	current := c.items["state"]
	if current == nil || c.turnRef != "" {
		return nil
	}
	var activity any
	if count := c.backgroundCount(); count > 0 {
		activity = "等 " + strconv.Itoa(count) + " 个后台命令结束"
	}
	state := maps.Clone(current)
	if state["activity"] == activity {
		return nil
	}
	state["activity"] = activity
	return []chatItem{c.put("state", at, state)}
}

func (c *chatDriver) markCodexBackground(at int64) []chatItem {
	var updates []chatItem
	for _, id := range c.order {
		item := c.items[id]
		if item["name"] == "commandExecution" && item["status"] == "running" && item["background"] != true {
			c.codexBackground.running[id] = true
			updated := maps.Clone(item)
			updated["background"] = true
			if c.codexBackground.processes[id] != "" {
				updated["stoppable"] = true
			}
			updates = append(updates, c.put(id, at, updated))
		}
	}
	return append(updates, c.codexBackgroundActivity(at)...)
}

func (c *chatDriver) unlistedCodexBackground() []string {
	var ids []string
	for id := range c.codexBackground.running {
		if c.codexBackground.processes[id] == "" && !c.codexBackground.listed[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *chatDriver) recordCodexBackgroundRequest(frame jsonrpc.Frame, id string) {
	switch frame.Method {
	case codexListTerminals:
		c.codexBackground.listing = id
		for _, itemID := range c.unlistedCodexBackground() {
			c.codexBackground.listed[itemID] = true
		}
	case codexStopTerminal:
		var target struct{ ProcessID string }
		if json.Unmarshal(frame.Params, &target) == nil && target.ProcessID != "" {
			for itemID, process := range c.codexBackground.processes {
				if process == target.ProcessID && c.items[itemID]["status"] == "running" {
					c.codexBackground.stops[id] = itemID
					break
				}
			}
		}
	}
}

func (c *chatDriver) codexBackgroundResponse(method, id string, frame jsonrpc.Frame, at int64) []chatItem {
	if method == codexListTerminals {
		if c.codexBackground.listing == id {
			c.codexBackground.listing = ""
		}
		var list codexTerminalList
		if json.Unmarshal(frame.Result, &list) != nil {
			return nil
		}
		var items []chatItem
		for _, terminal := range list.Data {
			itemID := "t:" + terminal.ItemID
			item := c.items[itemID]
			if terminal.ProcessID == "" || item["name"] != "commandExecution" || item["status"] != "running" {
				continue
			}
			c.codexBackground.processes[itemID] = terminal.ProcessID
			if item["background"] == true && item["stoppable"] != true {
				updated := maps.Clone(item)
				updated["stoppable"] = true
				items = append(items, c.put(itemID, at, updated))
			}
		}
		return items
	}
	var result struct{ Terminated *bool }
	_ = json.Unmarshal(frame.Result, &result)
	if c.codexBackground.stops[id] != "" && (frame.Error != nil || result.Terminated != nil && !*result.Terminated) {
		delete(c.codexBackground.stops, id)
		problem := "它已经结束了"
		if frame.Error != nil {
			problem = frame.Error.Message
		}
		return []chatItem{c.put("background-stop:"+id, at, chatItem{
			"kind": "notice", "level": "warning", "text": "没能停止后台命令：" + problem,
		})}
	}
	return nil
}

func (c *chatDriver) finishCodexCommand(id string) bool {
	delete(c.codexBackground.processes, id)
	delete(c.codexBackground.listed, id)
	delete(c.codexBackground.running, id)
	stopped := false
	for request, item := range c.codexBackground.stops {
		if item == id {
			delete(c.codexBackground.stops, request)
			stopped = true
		}
	}
	return stopped
}

func (s *Server) stopBackground(ctx context.Context, conn *daemon.Client, stage *chatSession, itemID string) error {
	switch stage.chat.agent {
	case "claude":
		return s.stopClaudeBackground(ctx, conn, stage, itemID)
	case "codex":
		if stage.starting || !stage.chat.ready() {
			return protocol.Reject("chat-starting", "the agent is still starting")
		}
		chat := stage.chat
		item, process := chat.items[itemID], chat.codexBackground.processes[itemID]
		if process == "" || item["background"] != true || item["status"] != "running" {
			return protocol.Reject("chat-not-stoppable", "that work is not running in the background")
		}
		for _, pending := range chat.codexBackground.stops {
			if pending == itemID {
				return nil
			}
		}
		return s.sendCodex(ctx, conn, stage, jsonrpc.Request("helico-stop-"+uuid.NewString(), codexStopTerminal,
			map[string]string{"threadId": chat.threadID, "processId": process}), "")
	default:
		return protocol.Reject("chat-no-stop", "this agent cannot stop its background work on request")
	}
}
