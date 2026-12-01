package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"helico/internal/attachments"
	"helico/internal/protocol"
)

// Protocol 19 clients expose this diagnostic when no domain-specific translation exists.
type taskParamIssue struct {
	Origin    string   `json:"origin,omitempty"`
	Expected  string   `json:"expected,omitempty"`
	Code      string   `json:"code"`
	Values    []string `json:"values,omitempty"`
	Format    string   `json:"format,omitempty"`
	Pattern   string   `json:"pattern,omitempty"`
	Minimum   *int     `json:"minimum,omitempty"`
	Maximum   int      `json:"maximum,omitempty"`
	Inclusive *bool    `json:"inclusive,omitempty"`
	Path      []any    `json:"path"`
	Message   string   `json:"message"`
}

// Numeric format checks emit their fields in a different order from string checks.
type taskParamNumberIssue struct {
	Expected  string `json:"expected,omitempty"`
	Format    string `json:"format,omitempty"`
	Code      string `json:"code"`
	Received  string `json:"received,omitempty"`
	Minimum   int64  `json:"minimum,omitempty"`
	Maximum   int64  `json:"maximum,omitempty"`
	Note      string `json:"note,omitempty"`
	Origin    string `json:"origin,omitempty"`
	Inclusive bool   `json:"inclusive,omitempty"`
	Path      []any  `json:"path"`
	Message   string `json:"message"`
}

type taskParamIssues []any

func (issues taskParamIssues) err() error {
	if len(issues) == 0 {
		return nil
	}
	var message bytes.Buffer
	encoder := json.NewEncoder(&message)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(issues)
	return invalid(strings.TrimSuffix(message.String(), "\n"))
}

func taskParamType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "undefined"
	}
	switch raw[0] {
	case 'n':
		return "null"
	case 't', 'f':
		return "boolean"
	case '"':
		return "string"
	case '[':
		return "array"
	case '{':
		return "object"
	default:
		return "number"
	}
}

func (issues *taskParamIssues) wrongType(raw json.RawMessage, expected string, path []any) {
	*issues = append(*issues, taskParamIssue{Expected: expected, Code: "invalid_type", Path: path,
		Message: fmt.Sprintf("Invalid input: expected %s, received %s", expected, taskParamType(raw))})
}

func (issues *taskParamIssues) object(raw json.RawMessage, path []any) map[string]json.RawMessage {
	fields, err := object(raw)
	if err != nil {
		issues.wrongType(raw, "object", path)
	}
	return fields
}

func (issues *taskParamIssues) params(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return map[string]json.RawMessage{}
	}
	return issues.object(raw, []any{})
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	var issues taskParamIssues
	issues.params(raw)
	return issues.err()
}

func (issues *taskParamIssues) checkLength(length, minLength, maxLength int, origin string, path []any) {
	unit := "characters"
	if origin == "array" {
		unit = "items"
	}
	if length < minLength {
		*issues = append(*issues, taskParamIssue{Origin: origin, Code: "too_small", Minimum: &minLength, Inclusive: new(true), Path: path,
			Message: fmt.Sprintf("Too small: expected %s to have >=%d %s", origin, minLength, unit)})
	}
	if maxLength > 0 && length > maxLength {
		*issues = append(*issues, taskParamIssue{Origin: origin, Code: "too_big", Maximum: maxLength, Inclusive: new(true), Path: path,
			Message: fmt.Sprintf("Too big: expected %s to have <=%d %s", origin, maxLength, unit)})
	}
}

const taskTextWhitespace = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func (issues *taskParamIssues) text(raw json.RawMessage, path []any, minLength, maxLength int, trim bool) *string {
	inputType := taskParamType(raw)
	if inputType != "string" {
		issues.wrongType(raw, "string", path)
		if inputType == "array" {
			var items []json.RawMessage
			_ = json.Unmarshal(raw, &items)
			issues.checkLength(len(items), minLength, maxLength, "array", path)
		}
		return nil
	}
	var value string
	_ = json.Unmarshal(raw, &value)
	if trim {
		value = strings.Trim(value, taskTextWhitespace)
	}
	issues.checkLength(utf8.RuneCountInString(value), minLength, maxLength, "string", path)
	return &value
}

func (issues *taskParamIssues) boolean(raw json.RawMessage, path []any) *bool {
	if taskParamType(raw) != "boolean" {
		issues.wrongType(raw, "boolean", path)
		return nil
	}
	value := string(raw) == "true"
	return &value
}

func (issues *taskParamIssues) number(raw json.RawMessage, path []any) (float64, bool) {
	if taskParamType(raw) != "number" {
		issues.wrongType(raw, "number", path)
		return 0, false
	}
	value, _ := strconv.ParseFloat(string(raw), 64)
	if math.IsInf(value, 0) {
		received := "Infinity"
		if value < 0 {
			received = "-Infinity"
		}
		*issues = append(*issues, taskParamNumberIssue{Expected: "number", Code: "invalid_type", Received: received, Path: path,
			Message: "Invalid input: expected number, received " + received})
		return 0, false
	}
	return value, true
}

func (issues *taskParamIssues) integer(raw json.RawMessage, path []any, minimum, maximum int) int64 {
	return issues.boundedInteger(raw, path, minimum, maximum, true)
}

const safeRPCInteger = 1<<53 - 1

func (issues *taskParamIssues) integerValue(raw json.RawMessage, path []any) (float64, bool) {
	value, ok := issues.number(raw, path)
	if !ok {
		return 0, false
	}
	if math.Trunc(value) != value {
		*issues = append(*issues, taskParamNumberIssue{Expected: "int", Format: "safeint", Code: "invalid_type", Path: path,
			Message: "Invalid input: expected int, received number"})
		return 0, false
	}
	const safeIntegerNote = "Integers must be within the safe integer range."
	if value < -safeRPCInteger {
		*issues = append(*issues, taskParamNumberIssue{Code: "too_small", Minimum: -safeRPCInteger, Note: safeIntegerNote,
			Origin: "int", Inclusive: true, Path: path, Message: fmt.Sprintf("Too small: expected int to be >=%d", -int64(safeRPCInteger))})
	} else if value > safeRPCInteger {
		*issues = append(*issues, taskParamNumberIssue{Code: "too_big", Maximum: safeRPCInteger, Note: safeIntegerNote,
			Origin: "int", Inclusive: true, Path: path, Message: fmt.Sprintf("Too big: expected int to be <=%d", int64(safeRPCInteger))})
	}
	return value, true
}

func (issues *taskParamIssues) boundedInteger(raw json.RawMessage, path []any, minimum, maximum int, minimumInclusive bool) int64 {
	value, ok := issues.integerValue(raw, path)
	if !ok {
		return 0
	}
	if value < float64(minimum) || (!minimumInclusive && value == float64(minimum)) {
		operator := ">"
		if minimumInclusive {
			operator = ">="
		}
		*issues = append(*issues, taskParamIssue{Origin: "number", Code: "too_small", Minimum: &minimum, Inclusive: &minimumInclusive, Path: path,
			Message: fmt.Sprintf("Too small: expected number to be %s%d", operator, minimum)})
		return 0
	}
	if maximum > 0 && value > float64(maximum) {
		*issues = append(*issues, taskParamIssue{Origin: "number", Code: "too_big", Maximum: maximum, Inclusive: new(true), Path: path,
			Message: fmt.Sprintf("Too big: expected number to be <=%d", maximum)})
		return 0
	}
	if value < -safeRPCInteger || value > safeRPCInteger {
		return 0
	}
	return int64(value)
}

func (issues *taskParamIssues) enum(raw json.RawMessage, path []any, options []string) string {
	var value string
	if json.Unmarshal(raw, &value) == nil && slices.Contains(options, value) {
		return value
	}
	quoted := make([]string, len(options))
	for i, option := range options {
		quoted[i] = fmt.Sprintf("%q", option)
	}
	*issues = append(*issues, taskParamIssue{Code: "invalid_value", Values: options, Path: path,
		Message: "Invalid option: expected one of " + strings.Join(quoted, "|")})
	return ""
}

func (issues *taskParamIssues) array(raw json.RawMessage, name string, minimum, maximum int, item func(json.RawMessage, int)) {
	issues.arrayAt(raw, []any{name}, minimum, maximum, item)
}

func (issues *taskParamIssues) arrayAt(raw json.RawMessage, path []any, minimum, maximum int, item func(json.RawMessage, int)) {
	switch taskParamType(raw) {
	case "array":
		var values []json.RawMessage
		_ = json.Unmarshal(raw, &values)
		for i, value := range values {
			item(value, i)
		}
		issues.checkLength(len(values), minimum, maximum, "array", path)
	case "string":
		issues.wrongType(raw, "array", path)
		var value string
		_ = json.Unmarshal(raw, &value)
		issues.checkLength(utf8.RuneCountInString(value), minimum, maximum, "string", path)
	default:
		issues.wrongType(raw, "array", path)
	}
}

var taskParamUUID = regexp.MustCompile(`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

func (issues *taskParamIssues) format(raw json.RawMessage, path []any, re *regexp.Regexp, format string) string {
	value := issues.text(raw, path, 0, 0, false)
	if value == nil {
		return ""
	}
	return issues.matchFormat(*value, path, re, format)
}

func (issues *taskParamIssues) matchFormat(value string, path []any, re *regexp.Regexp, format string) string {
	if re.MatchString(value) {
		return value
	}
	pattern := "/" + re.String() + "/"
	message := "Invalid string: must match pattern " + pattern
	if format == "uuid" {
		message = "Invalid UUID"
	}
	*issues = append(*issues, taskParamIssue{Origin: "string", Code: "invalid_format", Format: format, Pattern: pattern,
		Path: path, Message: message})
	return ""
}

var taskStatusParams = []string{string(protocol.Pending), string(protocol.Running), string(protocol.Review), string(protocol.Done), string(protocol.Abandoned)}

func parseTaskStatus(raw json.RawMessage) (protocol.TaskStatus, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var issues taskParamIssues
	status := issues.enum(raw, []any{"status"}, taskStatusParams)
	return protocol.TaskStatus(status), issues.err()
}

func parseTaskID(raw json.RawMessage) (string, error) {
	var issues taskParamIssues
	id := issues.text(raw, []any{"id"}, 1, 0, false)
	if err := issues.err(); err != nil {
		return "", err
	}
	return *id, nil
}

func (issues *taskParamIssues) taskReason(raw json.RawMessage) *string {
	if len(raw) == 0 {
		return nil
	}
	value := issues.text(raw, []any{"reason"}, 0, 500, true)
	if value == nil || *value == "" {
		return nil
	}
	return value
}

func parseTaskFields(raw map[string]json.RawMessage, create bool) (taskFields, error) {
	var issues taskParamIssues
	var input taskFields
	if value := raw["details"]; len(value) > 0 {
		input.Details = issues.text(value, []any{"details"}, 0, 100000, false)
	}
	for _, list := range []struct {
		name    string
		maximum int
		target  **[]string
	}{{"repos", protocol.MaxTaskRepos, &input.Repos}, {"dependsOn", 50, &input.DependsOn}} {
		if value := raw[list.name]; len(value) > 0 {
			values := []string{}
			issues.array(value, list.name, 0, list.maximum, func(item json.RawMessage, index int) {
				if text := issues.text(item, []any{list.name, index}, 1, 0, true); text != nil {
					values = append(values, *text)
				}
			})
			*list.target = &values
		}
	}
	input.Agent, input.SquadID = raw["agent"], raw["squadId"]
	if len(input.Agent) > 0 && string(input.Agent) != "null" {
		issues.enum(input.Agent, []any{"agent"}, agentKinds)
	}
	if len(input.SquadID) > 0 && string(input.SquadID) != "null" {
		issues.format(input.SquadID, []any{"squadId"}, taskParamUUID, "uuid")
	}
	if !create {
		if value := issues.text(raw["id"], []any{"id"}, 1, 0, false); value != nil {
			input.ID = *value
		}
	}
	if title := raw["title"]; create || len(title) > 0 {
		input.Title = issues.text(title, []any{"title"}, 1, 200, true)
	}
	if create {
		input.Images = issues.images(raw["images"])
	} else {
		if value := raw["autoRun"]; len(value) > 0 {
			input.AutoRun = issues.boolean(value, []any{"autoRun"})
		}
		input.Launch = issues.launch(raw["launch"])
		input.Starts = issues.starts(raw["starts"])
		input.References = issues.references(raw["references"])
	}
	return input, issues.err()
}

func (issues *taskParamIssues) images(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	type imageRef struct {
		ID   json.RawMessage `json:"id"`
		Name *string         `json:"name"`
	}
	images := []imageRef{}
	issues.array(raw, "images", 0, maxTaskImages, func(item json.RawMessage, index int) {
		if image := issues.object(item, []any{"images", index}); image != nil {
			issues.format(image["id"], []any{"images", index, "id"}, attachments.ID, "regex")
			name := issues.text(image["name"], []any{"images", index, "name"}, 0, maxTaskImageName, true)
			images = append(images, imageRef{ID: image["id"], Name: name})
		}
	})
	return encodeJSON(images)
}

func (issues *taskParamIssues) launch(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	fields := issues.object(raw, []any{"launch"})
	patch := make(map[string]json.RawMessage, 4)
	if value := fields["permissionMode"]; len(value) > 0 {
		issues.enum(value, []any{"launch", "permissionMode"}, taskPermissionModes)
		patch["permissionMode"] = value
	}
	for _, name := range []string{"model", "effort"} {
		if value := fields[name]; len(value) > 0 {
			if string(value) != "null" {
				value = encodeJSON(issues.text(value, []any{"launch", name}, 1, 200, true))
			}
			patch[name] = value
		}
	}
	if value := fields["modelProvider"]; len(value) > 0 {
		if string(value) != "null" {
			issues.format(value, []any{"launch", "modelProvider"}, catalogProviderID, "regex")
		}
		patch["modelProvider"] = value
	}
	return patch
}

func (issues *taskParamIssues) starts(raw json.RawMessage) []taskRepoStart {
	if len(raw) == 0 {
		return nil
	}
	var starts []taskRepoStart
	issues.array(raw, "starts", 0, protocol.MaxTaskRepos, func(item json.RawMessage, index int) {
		if fields := issues.object(item, []any{"starts", index}); fields != nil {
			var start taskRepoStart
			if path := issues.text(fields["path"], []any{"starts", index, "path"}, 1, 0, true); path != nil {
				start.Path = *path
			}
			if ref := fields["ref"]; string(ref) != "null" {
				start.Ref = issues.text(ref, []any{"starts", index, "ref"}, 1, 500, false)
			}
			starts = append(starts, start)
		}
	})
	return starts
}

func (issues *taskParamIssues) references(raw json.RawMessage) []taskRepoReference {
	if len(raw) == 0 {
		return nil
	}
	var references []taskRepoReference
	issues.array(raw, "references", 0, protocol.MaxTaskRepos, func(item json.RawMessage, index int) {
		if fields := issues.object(item, []any{"references", index}); fields != nil {
			var reference taskRepoReference
			if path := issues.text(fields["path"], []any{"references", index, "path"}, 1, 0, true); path != nil {
				reference.Path = *path
			}
			if value := issues.boolean(fields["reference"], []any{"references", index, "reference"}); value != nil {
				reference.Reference = *value
			}
			references = append(references, reference)
		}
	})
	return references
}
