package core

import "encoding/json"

type gitQueryParams struct {
	gitTarget
	Ref, Query, SHA, File, Remote, Name string
	Offset                              int64
	Tips                                []string
	Parent, Base                        *string
	Direct, Staged                      bool
}

type unionParamIssue struct {
	Code          string   `json:"code"`
	Expected      string   `json:"expected,omitempty"`
	Errors        []any    `json:"errors,omitzero"`
	Note          string   `json:"note,omitempty"`
	Discriminator string   `json:"discriminator,omitempty"`
	Options       []string `json:"options,omitempty"`
	Path          []any    `json:"path"`
	Message       string   `json:"message"`
}

func parseGitQueryParams(method string, raw json.RawMessage) (gitQueryParams, error) {
	var input gitQueryParams
	var issues taskParamIssues
	fields := map[string]json.RawMessage{}
	if len(raw) != 0 && string(raw) != "null" {
		fields, _ = object(raw)
	}
	if fields == nil {
		issues = append(issues, unionParamIssue{Code: "invalid_type", Expected: "object", Path: []any{},
			Message: "Invalid input: expected object, received " + taskParamType(raw)})
		if method != "git.status" {
			issues.wrongType(raw, "object", []any{})
		}
		return input, issues.err()
	}
	text := func(key string, minimum, maximum int) string {
		if value := issues.text(fields[key], []any{key}, minimum, maximum, false); value != nil {
			return *value
		}
		return ""
	}
	_ = json.Unmarshal(fields["kind"], &input.Kind)
	switch input.Kind {
	case "task", "conversation":
		input.ID = text("id", 1, 0)
		input.Project = text("project", 1, 0)
	case "project":
		input.Project = text("project", 1, 0)
	default:
		issues = append(issues, unionParamIssue{Code: "invalid_union", Errors: []any{}, Note: "No matching discriminator",
			Discriminator: "kind", Options: []string{"task", "conversation", "project"}, Path: []any{"kind"},
			Message: "Invalid discriminator value. Expected 'task' | 'conversation' | 'project'"})
	}
	switch method {
	case "git.history":
		input.Ref = text("ref", 0, 0)
		if _, ok := fields["query"]; ok {
			input.Query = text("query", 0, 500)
		}
		if value, ok := fields["offset"]; ok {
			input.Offset = issues.integer(value, []any{"offset"}, 0, 0)
		}
		if value, ok := fields["tips"]; ok {
			input.Tips = []string{}
			issues.array(value, "tips", 0, 0, func(item json.RawMessage, index int) {
				if tip := issues.text(item, []any{"tips", index}, 0, 0, false); tip != nil {
					input.Tips = append(input.Tips, *tip)
				}
			})
		}
	case "git.detail":
		input.SHA = text("sha", 0, 0)
		if value, ok := fields["parent"]; ok {
			input.Parent = issues.text(value, []any{"parent"}, 0, 0, false)
		}
	case "git.containing":
		input.SHA = text("sha", 0, 0)
	case "git.diff":
		if string(fields["base"]) != "null" {
			input.Base = issues.text(fields["base"], []any{"base"}, 0, 0, false)
		}
		input.SHA = text("sha", 0, 0)
		input.File = text("file", 0, 0)
	case "git.workingDiff":
		input.File = text("file", 1, 0)
		input.Staged = isTrue(issues.boolean(fields["staged"], []any{"staged"}))
	case "git.compare":
		input.Ref = text("ref", 0, 0)
		if value, ok := fields["direct"]; ok {
			input.Direct = isTrue(issues.boolean(value, []any{"direct"}))
		}
	case "git.outgoing":
		input.Remote = text("remote", 1, 200)
		input.Name = text("name", 1, 500)
	}
	return input, issues.err()
}
