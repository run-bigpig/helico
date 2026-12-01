package core

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"helico/internal/store"
)

var chatCommandName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:-]*$`)

func savedText(issues *taskParamIssues, raw json.RawMessage, name string, minimum, maximum int, trim bool) *string {
	return issues.text(raw, []any{name}, minimum, maximum, trim)
}

func savedNullableText(issues *taskParamIssues, raw json.RawMessage, name string, maximum int, trim bool) *string {
	if taskParamType(raw) == "null" {
		return nil
	}
	return savedText(issues, raw, name, 1, maximum, trim)
}

type savedCommandInput struct {
	id          string
	name        *string
	description *string
	prompt      *string
	label       *string
	command     *string
	projectPath *string
	run         *bool
	pinned      *bool
}

func parseSavedCommand(method string, raw json.RawMessage) (savedCommandInput, error) {
	var input savedCommandInput
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return input, issues.err()
	}
	saving := method == "chatCommands.save" || method == "terminalCommands.save"
	switch method {
	case "chatCommands.save":
		input.name = savedText(&issues, fields["name"], "name", 1, 40, true)
		if input.name != nil && !chatCommandName.MatchString(*input.name) {
			const pattern = `/^[a-z0-9][a-z0-9_:-]*$/i`
			issues = append(issues, taskParamIssue{Origin: "string", Code: "invalid_format", Format: "regex",
				Pattern: pattern, Path: []any{"name"}, Message: "Invalid string: must match pattern " + pattern})
		}
		input.description = savedText(&issues, fields["description"], "description", 0, 200, true)
		input.prompt = savedText(&issues, fields["prompt"], "prompt", 1, 20000, true)
	case "terminalCommands.save":
		input.label = savedText(&issues, fields["label"], "label", 0, 80, true)
		input.command = savedText(&issues, fields["command"], "command", 1, 4000, true)
		input.run = issues.boolean(fields["run"], []any{"run"})
	}
	if saving {
		input.projectPath = savedNullableText(&issues, fields["projectPath"], "projectPath", 0, false)
	}
	if id, provided := fields["id"]; provided || !saving {
		input.id = issues.format(id, []any{"id"}, taskParamUUID, "uuid")
	}
	if method == "chatCommands.pin" {
		input.pinned = issues.boolean(fields["pinned"], []any{"pinned"})
	}
	return input, issues.err()
}

func (s *Server) savedCommandCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "chatCommands.list" || method == "terminalCommands.list" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		if method == "chatCommands.list" {
			return s.db.ChatCommands(ctx)
		}
		return s.db.TerminalCommands(ctx)
	}
	input, err := parseSavedCommand(method, raw)
	if err != nil {
		return nil, err
	}

	s.commandWrites.Lock()
	defer s.commandWrites.Unlock()
	var result any = terminalOK
	var changed bool
	switch method {
	case "chatCommands.save":
		result, err = s.db.SaveChatCommand(ctx, store.ChatCommand{ID: input.id, Name: *input.name,
			Description: *input.description, Prompt: *input.prompt, ProjectPath: input.projectPath})
		changed = true
	case "chatCommands.pin":
		result, changed, err = s.db.PinChatCommand(ctx, input.id, *input.pinned)
	case "chatCommands.delete":
		changed, err = s.db.DeleteChatCommand(ctx, input.id)
	case "terminalCommands.save":
		result, err = s.db.SaveTerminalCommand(ctx, store.TerminalCommand{ID: input.id, Label: *input.label,
			Command: *input.command, Run: *input.run, ProjectPath: input.projectPath})
		changed = true
	case "terminalCommands.delete":
		changed, err = s.db.DeleteTerminalCommand(ctx, input.id)
	}
	if err != nil || !changed {
		return result, err
	}
	if strings.HasPrefix(method, "chatCommands.") {
		if commands, err := s.db.ChatCommands(s.ctx); err == nil {
			s.broadcast("chatCommands.changed", map[string]any{"commands": commands})
		}
	} else if commands, err := s.db.TerminalCommands(s.ctx); err == nil {
		s.broadcast("terminalCommands.changed", map[string]any{"commands": commands})
	}
	return result, nil
}
