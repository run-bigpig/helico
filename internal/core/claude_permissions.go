package core

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"

	"helico/internal/agents/claude"
	"helico/internal/daemon"
	"helico/internal/protocol"
	"helico/internal/store"
)

type claudeQuestionOption struct {
	Label       string  `json:"label"`
	Description *string `json:"description"`
}

type claudeQuestion struct {
	ID          string                 `json:"id"`
	Text        string                 `json:"question"`
	Header      string                 `json:"header"`
	MultiSelect bool                   `json:"multiSelect"`
	Options     []claudeQuestionOption `json:"options"`
}

func claudeToolTitle(name string, input map[string]json.RawMessage) string {
	if name == "ExitPlanMode" {
		return "计划"
	}
	for _, field := range []string{"command", "file_path", "pattern", "url", "query", "description", "path"} {
		if text := strings.TrimSpace(claudeField(input, field)); text != "" {
			line, _, _ := strings.Cut(text, "\n")
			runes := []rune(line)
			if len(runes) > 200 {
				line = string(runes[:200]) + "…"
			}
			return line
		}
	}
	return name
}

func claudeField(input map[string]json.RawMessage, field string) string {
	var text string
	_ = json.Unmarshal(input[field], &text)
	return text
}

func (c *chatDriver) claudeTool(block claude.Block, at int64) chatItem {
	if block.ID == "" || slices.Contains([]string{"AskUserQuestion", "ToolSearch", "ExitPlanMode"}, block.Name) {
		return nil
	}
	var input map[string]json.RawMessage
	_ = json.Unmarshal(block.Input, &input)
	if c.permission == "plan" && slices.Contains([]string{"Write", "Edit", "MultiEdit"}, block.Name) {
		path := strings.ReplaceAll(claudeField(input, "file_path"), "\\", "/")
		if strings.Contains(path, "/plans/") && strings.HasSuffix(path, ".md") {
			return nil
		}
	}
	id := "t:" + block.ID
	if previous := c.items[id]; previous != nil {
		return nil
	}
	shown := any(nil)
	if len(input) != 0 {
		var formatted bytes.Buffer
		if json.Indent(&formatted, block.Input, "", "  ") == nil {
			shown = clipClaudeText(formatted.String(), 4000)
		}
	}
	switch block.Name {
	case "Bash", "Monitor":
		shown = optionalText(claudeField(input, "command"))
	case "Read", "Write", "Edit", "MultiEdit", "Glob", "Grep", "WebFetch", "WebSearch":
		shown = nil
	}
	return c.put(id, at, chatItem{
		"kind": "tool", "name": block.Name, "title": claudeToolTitle(block.Name, input),
		"description": optionalText(strings.TrimSpace(claudeField(input, "description"))), "input": shown,
		"status": "running", "output": nil, "diffs": claudeInputDiffs(block.Name, input),
	})
}

func (c *chatDriver) claudeToolResults(frame claude.Frame, at int64) []chatItem {
	if frame.Replay || frame.ParentTool != "" {
		return nil
	}
	var blocks []claude.Block
	_ = json.Unmarshal(frame.Message.Content, &blocks)
	var items []chatItem
	for _, block := range blocks {
		id := "t:" + block.ToolUseID
		if block.Type != "tool_result" {
			continue
		}
		tool := c.items[id]
		if tool == nil {
			items = append(items, c.claudeChecklistResult(block, frame.ToolResult, at)...)
			continue
		}
		status := "done"
		if block.Error {
			status = "failed"
			for _, item := range c.page() {
				if item["toolItemId"] == id && item["resolution"] == "denied" {
					status = "denied"
				}
			}
		}
		var output string
		if json.Unmarshal(block.Content, &output) != nil {
			var parts []claude.Block
			_ = json.Unmarshal(block.Content, &parts)
			var lines []string
			for _, part := range parts {
				if part.Type == "text" {
					lines = append(lines, part.Text)
				}
			}
			output = strings.Join(lines, "\n")
		}
		output = clipClaudeText(output, 20_000)
		updated := maps.Clone(tool)
		updated["status"], updated["output"] = status, optionalText(output)
		if block.Error && c.claude.stopping && status != "denied" {
			updated["status"] = "interrupted"
		}
		if !block.Error {
			if earlier, ok := tool["diffs"].([]chatDiff); ok {
				updated["diffs"] = claudeResultDiffs(earlier, frame.ToolResult)
			}
			for _, background := range c.claude.background {
				if background.toolID == block.ToolUseID {
					updated["status"], updated["background"], updated["stoppable"] = "running", true, true
					break
				}
			}
		}
		if tool["name"] == "Bash" && updated["status"] == "done" {
			updated["execution"] = map[string]any{"status": "completed", "exitCode": nil}
		}
		items = append(items, c.put(id, at, updated))
	}
	return items
}

func (c *chatDriver) claudeAsked(id string, request claude.Permission, at int64) []chatItem {
	if id == "" {
		return nil
	}
	if request.Subtype != "can_use_tool" {
		c.claude.unanswered[id] = false
		return nil
	}
	if c.locked {
		c.claude.unanswered[id] = true
		return nil
	}
	approval := chatApproval{Claude: &request, Plan: request.Tool == "ExitPlanMode"}
	var toolItemID *string
	if request.ToolUseID != "" {
		toolItemID = optionalText("t:" + request.ToolUseID)
	}
	if request.Tool == "AskUserQuestion" {
		var questions []claudeQuestion
		_ = json.Unmarshal(request.Input["questions"], &questions)
		if len(questions) == 0 {
			c.claude.unanswered[id] = false
			return nil
		}
		for i := range questions {
			questions[i].ID = questions[i].Text
			if questions[i].Options == nil {
				questions[i].Options = []claudeQuestionOption{}
			}
		}
		c.pending[id] = approval
		return []chatItem{c.put("q:"+id, at, chatItem{
			"kind": "question", "requestId": id, "questions": questions, "answers": nil, "resolution": nil,
		})}
	}
	if request.Tool == "Bash" {
		// The CLI can suggest all of Bash. A one-time approval is always available.
		request.Suggestions = claude.BashSuggestions(claudeField(request.Input, "command"))
	}
	c.pending[id] = approval
	detail := request.Description
	decisions := []string{"allow", "deny"}
	if approval.Plan {
		detail = claudeField(request.Input, "plan")
	}
	if approval.Plan || len(request.Suggestions) > 0 {
		decisions = []string{"allow", "allowForSession", "deny"}
	}
	item := chatItem{
		"kind": "approval", "requestId": id, "tool": request.Tool, "toolItemId": toolItemID,
		"title": claudeToolTitle(request.Tool, request.Input), "detail": optionalText(detail),
		"decisions": decisions, "resolution": nil,
	}
	if !approval.Plan {
		reason := strings.TrimSpace(request.Reason)
		if strings.EqualFold(strings.TrimSuffix(reason, "."), "This command requires approval") {
			reason = ""
		}
		item["reason"], item["choices"] = optionalText(reason), claudeChoices(decisions, request.Suggestions)
	}
	return []chatItem{c.put("a:"+id, at, item)}
}

func claudeChoices(decisions []string, suggestions []json.RawMessage) []map[string]any {
	choices := make([]map[string]any, 0, len(decisions))
	for _, decision := range decisions {
		grants := []map[string]any{}
		if decision == "allowForSession" {
			for _, suggestion := range suggestions {
				var update struct {
					Type, Destination, Behavior, Mode string
					Directories                       []string
					Rules                             []struct{ ToolName, RuleContent string }
				}
				_ = json.Unmarshal(suggestion, &update)
				kind, scope, behavior := "other", "run", "allow"
				values := []string{}
				switch update.Destination {
				case "localSettings":
					scope = "local"
				case "projectSettings":
					scope = "project"
				case "userSettings":
					scope = "user"
				}
				switch update.Type {
				case "addRules", "replaceRules":
					kind = "rules"
					if update.Behavior == "ask" || update.Behavior == "deny" {
						behavior = update.Behavior
					}
					for _, rule := range update.Rules {
						value := rule.ToolName
						if rule.RuleContent != "" {
							value += "(" + rule.RuleContent + ")"
						}
						values = append(values, value)
					}
				case "setMode":
					kind, values = "mode", []string{claudeModeName(update.Mode)}
				case "addDirectories":
					kind, values = "directories", append(values, update.Directories...)
				}
				grants = append(grants, map[string]any{"kind": kind, "values": values, "scope": scope, "behavior": behavior})
			}
		}
		choices = append(choices, map[string]any{"id": decision, "decision": decision, "grants": grants})
	}
	return choices
}

func (c *chatDriver) claudeResolved(response claude.Response, at int64) []chatItem {
	pending, found := c.pending[response.ID]
	if !found || pending.Claude == nil {
		return nil
	}
	var body struct {
		Behavior           string
		Interrupt          bool
		Message            string
		UpdatedInput       struct{ Answers map[string]string }
		UpdatedPermissions []struct{ Mode string }
	}
	if json.Unmarshal(response.Body, &body) != nil {
		return nil
	}
	resolution := "denied"
	switch {
	case body.Interrupt:
		resolution = "cancelled"
	case pending.Claude.Tool == "AskUserQuestion":
		resolution = "cancelled"
		if body.Behavior == "allow" {
			resolution = "answered"
		}
	case body.Behavior == "allow":
		resolution = "allowed"
		if len(body.UpdatedPermissions) > 0 {
			resolution = "allowedForSession"
		}
	}
	item := c.resolveApproval(response.ID, resolution, at)
	if resolution == "answered" && len(body.UpdatedInput.Answers) > 0 {
		answers := make(map[string][]string, len(body.UpdatedInput.Answers))
		for question, answer := range body.UpdatedInput.Answers {
			answers[question] = []string{answer}
		}
		item["answers"] = answers
	}
	if !pending.Plan && item["choices"] != nil {
		switch resolution {
		case "allowed":
			item["chosen"] = "allow"
		case "allowedForSession":
			item["chosen"] = "allowForSession"
		case "denied":
			item["chosen"] = "deny"
		}
	}
	if pending.Plan && body.Behavior == "allow" && len(body.UpdatedPermissions) > 0 {
		mode := claudeModeName(body.UpdatedPermissions[0].Mode)
		item["mode"] = mode
		if mode == "ask" {
			item["resolution"] = "allowed"
		}
		return append([]chatItem{item}, c.apply(chatRecord{Dir: "option", At: at, Option: "permissionMode", Value: mode})...)
	}
	items := []chatItem{item}
	if resolution == "denied" {
		note := body.Message
		if pending.Plan {
			note, _ = strings.CutPrefix(note, "Keep planning. ")
			if note == body.Message {
				note = ""
			}
		} else if note == "The user declined this tool call." {
			note = ""
		}
		if strings.TrimSpace(note) != "" {
			items = append(items, c.put("deny:"+response.ID, at, chatItem{
				"kind": "user", "text": note, "images": []chatImage{},
			}))
		}
	}
	return items
}

func (s *Server) answerClaudeRequests(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	ids := make([]string, 0, len(stage.chat.claude.unanswered))
	for id := range stage.chat.claude.unanswered {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		reply := claude.Reply(id, "error", "unsupported control request")
		if stage.chat.claude.unanswered[id] {
			reply = claude.Reply(id, "success", claude.Deny("", "This tool requires permission outside the channel's scope."))
		}
		if err := s.sendChatFrame(ctx, conn, stage, reply, nil, "", nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) interruptClaude(ctx context.Context, conn *daemon.Client, stage *chatSession) error {
	if stage.chat.turnRef == "" {
		return protocol.Reject("chat-idle", "no turn is running")
	}
	for _, id := range append(stage.chat.pendingIDs(false), stage.chat.pendingIDs(true)...) {
		if stage.chat.pending[id].Claude == nil {
			continue
		}
		reply := claude.Reply(id, "success", map[string]any{
			"behavior": "deny", "message": "The user interrupted the turn.", "interrupt": true,
		})
		if err := s.sendChatFrame(ctx, conn, stage, reply, nil, "", nil, nil); err != nil {
			return err
		}
	}
	frame := claude.Request("helico-interrupt-"+uuid.NewString(), "interrupt", nil)
	return s.sendChatFrame(ctx, conn, stage, frame, nil, "", nil, nil)
}

func (s *Server) respondToClaude(ctx context.Context, conn *daemon.Client, stage *chatSession,
	conversation store.Conversation, input conversationInput, approval chatApproval) error {
	request := approval.Claude
	var body map[string]any
	if input.Choice != "" {
		input.Decision = input.Choice
	}
	note := strings.TrimSpace(input.Message)
	if textLength(note) > 2000 {
		return invalid("message may contain at most 2000 characters")
	}
	markdown := claudeField(request.Input, "plan")
	switch {
	case request.Tool == "AskUserQuestion":
		if input.Decision == "deny" {
			body = claude.Deny(note, "The user declined to answer.")
		} else if input.Decision == "allow" && len(input.Answers) > 0 {
			answers := make(map[string]string, len(input.Answers))
			var questions []claudeQuestion
			_ = json.Unmarshal(request.Input["questions"], &questions)
			if len(input.Answers) != len(questions) {
				return invalid("answers must match the questions in the request")
			}
			for _, question := range questions {
				labels, found := input.Answers[question.Text]
				joined := strings.Join(labels, ", ")
				if !found || len(labels) > 20 || textLength(joined) > 4000 {
					return invalid("answers must match the questions in the request")
				}
				answers[question.Text] = joined
			}
			updated := make(map[string]json.RawMessage, len(request.Input)+1)
			maps.Copy(updated, request.Input)
			updated["answers"] = encodeJSON(answers)
			body = claude.Allow(updated, nil)
		}
	case approval.Plan && input.Decision == "deny":
		if note != "" {
			note = "Keep planning. " + note
		}
		body = claude.Deny(note, "Keep planning: revise the plan and present it again.")
	case approval.Plan && (input.Decision == "allow" || input.Decision == "allowForSession"):
		if conversation.PlanOnly || conversation.WorkspaceReadOnly {
			return protocol.Reject("plan-only", "this stage may only plan")
		}
		mode := input.Mode
		if mode == "" {
			mode = "ask"
			if input.Decision == "allowForSession" {
				mode = "acceptEdits"
			}
		}
		if mode == "plan" || validateChatOption(stage.chat.items["state"], "", "permissionMode", mode, false) != nil {
			return protocol.Reject("chat-option-invalid", "choose an available permission mode to carry out the plan")
		}
		permissions := []map[string]string{{"type": "setMode", "mode": claudeModes[mode], "destination": "session"}}
		body = claude.Allow(request.Input, permissions)
	case input.Decision == "deny":
		body = claude.Deny(note, "The user declined this tool call.")
	case input.Decision == "allow":
		body = claude.Allow(request.Input, nil)
	case input.Decision == "allowForSession" && len(request.Suggestions) > 0:
		body = claude.Allow(request.Input, request.Suggestions)
	}
	if body == nil {
		return protocol.Reject("chat-option-invalid", "this request does not offer that decision")
	}
	reply := claude.Reply(input.RequestID, "success", body)
	if err := s.sendChatFrame(ctx, conn, stage, reply, nil, "", nil, nil); err != nil {
		return err
	}
	if approval.Plan && conversation.TaskID != nil && input.Decision != "deny" && markdown != "" {
		_, err := s.keepTaskPlan(ctx, *conversation.TaskID, stage.chat.stageID, input.RequestID, conversation.Agent, markdown, true)
		return err
	}
	return nil
}
