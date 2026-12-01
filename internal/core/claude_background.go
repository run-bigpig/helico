package core

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"helico/internal/agents/claude"
	"helico/internal/daemon"
	"helico/internal/protocol"
)

type claudeBackground struct {
	toolID string
	kind   string
}

func (c *chatDriver) claudeSystem(frame claude.Frame, at int64) []chatItem {
	switch frame.Subtype {
	case "init":
		c.claude.suggested = ""
		if frame.SessionID != "" {
			c.threadID = frame.SessionID
		}
		if frame.Model != "" {
			c.model = frame.Model
		}
		if frame.Permission != "" && len(c.offeredModes) != 1 {
			c.permission = claudeModeName(frame.Permission)
		}
		if c.turnRef == "" && c.turns > 0 && len(c.claude.reported) > 0 {
			c.claude.resumedBy = c.claude.reported[0]
			c.claude.reported = c.claude.reported[1:]
			c.claude.resumes++
			c.turnRef, c.claude.output = "resume-"+strconv.Itoa(c.claude.resumes), 0
		}
		return c.refreshOptions(at)
	case "status":
		if frame.Permission != "" && len(c.offeredModes) != 1 {
			c.permission = claudeModeName(frame.Permission)
			return c.refreshOptions(at)
		}
	case "commands_changed":
		c.claude.commands = frame.Commands
		return c.refreshOptions(at)
	case "task_started", "task_notification":
		return c.claudeBackgroundEvent(frame, at)
	case "task_summary":
		if c.ready() {
			state := c.optionsState(at)
			state["activity"] = optionalText(frame.Detail)
			return []chatItem{c.put("state", at, state)}
		}
	}
	return nil
}

func (c *chatDriver) claudeBackgroundEvent(frame claude.Frame, at int64) []chatItem {
	if frame.TaskID == "" {
		return nil
	}
	if frame.Subtype == "task_started" {
		if !frame.Background {
			return nil
		}
		kind := "command"
		if frame.TaskType == "local_agent" {
			kind = "subagent"
		}
		task := claudeBackground{toolID: frame.TaskTool, kind: kind}
		c.claude.background[frame.TaskID] = task
		id := "t:" + task.toolID
		tool := c.items[id]
		if tool == nil || tool["status"] == "failed" || tool["status"] == "denied" {
			return nil
		}
		updated := maps.Clone(tool)
		updated["status"], updated["background"], updated["stoppable"] = "running", true, true
		return []chatItem{c.put(id, at, updated)}
	}
	task, found := c.claude.background[frame.TaskID]
	if !found {
		return nil
	}
	delete(c.claude.background, frame.TaskID)
	var stopped bool
	for id, target := range c.claude.stops {
		if target == frame.TaskID {
			delete(c.claude.stops, id)
			stopped = frame.Status == "stopped"
		}
	}
	c.claude.reported = append(c.claude.reported, task.kind)
	id := "t:" + task.toolID
	if frame.TaskTool != "" {
		id = "t:" + frame.TaskTool
	}
	var items []chatItem
	if tool := c.items[id]; tool != nil && tool["status"] == "running" {
		updated := maps.Clone(tool)
		updated["status"], updated["stoppable"] = "interrupted", false
		switch frame.Status {
		case "completed":
			updated["status"] = "done"
		case "failed":
			updated["status"] = "failed"
		case "stopped":
			if stopped {
				updated["stopReason"] = "user"
			} else if strings.Contains(strings.ToLower(frame.Summary), "time limit") {
				updated["stopReason"] = "timeLimit"
			}
		}
		if task.kind == "command" {
			if frame.Status == "completed" || frame.Status == "failed" {
				updated["execution"] = map[string]any{"status": frame.Status, "exitCode": nil}
			}
			if frame.Summary != "" {
				output := chatStateText(tool["output"])
				summary := frame.Summary
				if output != nil {
					summary = *output + "\n" + summary
				}
				updated["output"] = optionalText(summary)
			}
		}
		items = append(items, c.put(id, at, updated))
	}
	if c.turnRef == "" && c.ready() {
		state := c.optionsState(at)
		state["activity"] = c.claudeWaiting()
		items = append(items, c.put("state", at, state))
	}
	return items
}

func (c *chatDriver) claudeWaiting() *string {
	var agents, commands int
	for _, task := range c.claude.background {
		if task.kind == "subagent" {
			agents++
		} else {
			commands++
		}
	}
	var waits []string
	if agents > 0 {
		waits = append(waits, strconv.Itoa(agents)+" 个子 Agent 回来")
	}
	if commands > 0 {
		waits = append(waits, strconv.Itoa(commands)+" 个后台命令结束")
	}
	if len(waits) == 0 {
		return nil
	}
	return optionalText("等 " + strings.Join(waits, "、"))
}

func (s *Server) stopClaudeBackground(ctx context.Context, conn *daemon.Client, stage *chatSession, itemID string) error {
	if stage.starting || !stage.chat.ready() {
		return protocol.Reject("chat-starting", "the agent is still starting")
	}
	if stage.chat.claude != nil && strings.HasPrefix(itemID, "t:") {
		for id, task := range stage.chat.claude.background {
			if "t:"+task.toolID != itemID || stage.chat.items[itemID]["status"] != "running" {
				continue
			}
			for _, requested := range stage.chat.claude.stops {
				if requested == id {
					return nil
				}
			}
			frame := claude.Request("helico-stop-"+uuid.NewString(), "stop_task", map[string]any{"task_id": id})
			return s.sendChatFrame(ctx, conn, stage, frame, nil, "", nil, nil)
		}
	}
	return protocol.Reject("chat-not-stoppable", "that work is not running in the background")
}
