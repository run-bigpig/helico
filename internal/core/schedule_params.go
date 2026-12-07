package core

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"helico/internal/attachments"
	"helico/internal/protocol"
	"helico/internal/schedule"
)

type scheduleDiscriminatorIssue struct {
	Code          string   `json:"code"`
	Errors        []any    `json:"errors"`
	Note          string   `json:"note"`
	Discriminator string   `json:"discriminator"`
	Options       []string `json:"options"`
	Path          []any    `json:"path"`
	Message       string   `json:"message"`
}

func (issues *taskParamIssues) scheduleKind(fields map[string]json.RawMessage, path []any, options ...string) string {
	var kind string
	if json.Unmarshal(fields["kind"], &kind) == nil && slices.Contains(options, kind) {
		return kind
	}
	quoted := make([]string, len(options))
	for i, option := range options {
		quoted[i] = "'" + option + "'"
	}
	*issues = append(*issues, scheduleDiscriminatorIssue{
		Code: "invalid_union", Errors: []any{}, Note: "No matching discriminator",
		Discriminator: "kind", Options: options, Path: path,
		Message: "Invalid discriminator value. Expected " + strings.Join(quoted, " | "),
	})
	return ""
}

func (issues *taskParamIssues) scheduleTime(raw json.RawMessage) *float64 {
	if string(raw) == "null" {
		return nil
	}
	if value, ok := issues.number(raw, []any{"notBefore"}); ok {
		return &value
	}
	return nil
}

func (issues *taskParamIssues) scheduleImages(raw json.RawMessage) []string {
	var images []string
	if len(raw) == 0 {
		return images
	}
	images = []string{}
	issues.arrayAt(raw, []any{"target", "images"}, 0, 10, func(item json.RawMessage, i int) {
		image := issues.format(item, []any{"target", "images", i}, attachments.ID, "regex")
		images = append(images, image)
	})
	return images
}

func parseScheduledRequest(fields map[string]json.RawMessage) (scheduledTarget, *float64, error) {
	var issues taskParamIssues
	var target scheduledTarget
	if raw := issues.object(fields["target"], []any{"target"}); raw != nil {
		target.Kind = issues.scheduleKind(raw, []any{"target", "kind"}, "task", "conversation")
		switch target.Kind {
		case "task":
			if id := issues.text(raw["taskId"], []any{"target", "taskId"}, 1, 0, false); id != nil {
				target.TaskID = *id
			}
		case "conversation":
			target.ConversationID = issues.format(raw["conversationId"], []any{"target", "conversationId"}, taskParamUUID, "uuid")
			target.Text = issues.text(raw["text"], []any{"target", "text"}, 0, 100000, true)
			target.Images = issues.scheduleImages(raw["images"])
			if value := raw["resumes"]; len(value) > 0 {
				if limit := issues.object(value, []any{"target", "resumes"}); limit != nil {
					issues.text(limit["stageId"], []any{"target", "resumes", "stageId"}, 0, 0, false)
					issues.text(limit["itemId"], []any{"target", "resumes", "itemId"}, 0, 0, false)
				}
			}
			if value := raw["references"]; len(value) > 0 {
				target.References = []json.RawMessage{}
				issues.arrayAt(value, []any{"target", "references"}, 0, 1000, func(item json.RawMessage, _ int) {
					target.References = append(target.References, item)
				})
			}
			if value := raw["plan"]; len(value) > 0 {
				issues.text(value, []any{"target", "plan"}, 0, 0, false)
			}
		}
	}
	notBefore := issues.scheduleTime(fields["notBefore"])
	return target, notBefore, issues.err()
}

type routinePatch struct {
	Title    *string
	Enabled  *bool
	Schedule *schedule.Recurrence
	Target   *routineTarget
}

var routineClockPattern = regexp.MustCompile(schedule.ClockPattern)

var routineAgents = append(slices.Clone(agentKinds), "auto")

func parseRoutinePatch(fields map[string]json.RawMessage, create bool, issues *taskParamIssues) routinePatch {
	var patch routinePatch
	if value := fields["title"]; create || len(value) > 0 {
		patch.Title = issues.text(value, []any{"title"}, 1, 200, true)
	}
	if value := fields["schedule"]; create || len(value) > 0 {
		if raw := issues.object(value, []any{"schedule"}); raw != nil {
			recurrence := schedule.Recurrence{Kind: issues.scheduleKind(raw, []any{"schedule", "kind"}, "hourly", "daily", "weekdays", "weekly", "manual")}
			switch recurrence.Kind {
			case "hourly":
				if every, ok := issues.integerValue(raw["every"], []any{"schedule", "every"}); ok {
					recurrence.Every = int(every)
					if !recurrence.Valid() {
						*issues = append(*issues, taskParamIssue{Code: "custom", Path: []any{"schedule", "every"}, Message: "Invalid input"})
					}
				}
			case "daily", "weekdays":
				recurrence.Time = issues.format(raw["time"], []any{"schedule", "time"}, routineClockPattern, "regex")
			case "weekly":
				issues.arrayAt(raw["days"], []any{"schedule", "days"}, 1, 7, func(day json.RawMessage, i int) {
					value := issues.integer(day, []any{"schedule", "days", i}, 0, 6)
					recurrence.Days = append(recurrence.Days, int(value))
				})
				recurrence.Time = issues.format(raw["time"], []any{"schedule", "time"}, routineClockPattern, "regex")
			}
			patch.Schedule = &recurrence
		}
	}
	if value := fields["target"]; create || len(value) > 0 {
		if raw := issues.object(value, []any{"target"}); raw != nil {
			target := routineTarget{Kind: "new", ProjectPaths: []string{}}
			var kind string
			if json.Unmarshal(raw["kind"], &kind) != nil || kind != target.Kind {
				*issues = append(*issues, taskParamIssue{Code: "invalid_value", Values: []string{target.Kind},
					Path: []any{"target", "kind"}, Message: fmt.Sprintf("Invalid input: expected %q", target.Kind)})
			}
			target.Agent = issues.enum(raw["agent"], []any{"target", "agent"}, routineAgents)
			issues.arrayAt(raw["projectPaths"], []any{"target", "projectPaths"}, 0, protocol.MaxTaskRepos, func(item json.RawMessage, i int) {
				if path := issues.text(item, []any{"target", "projectPaths", i}, 1, 0, true); path != nil {
					target.ProjectPaths = append(target.ProjectPaths, *path)
				}
			})
			if text := issues.text(raw["text"], []any{"target", "text"}, 0, 100000, true); text != nil {
				target.Text = *text
			}
			target.Images = issues.scheduleImages(raw["images"])
			if model := raw["model"]; len(model) > 0 {
				target.Model = issues.text(model, []any{"target", "model"}, 1, 200, true)
			}
			if provider := raw["modelProvider"]; len(provider) > 0 {
				target.ModelProvider = new(issues.format(provider, []any{"target", "modelProvider"}, catalogProviderID, "regex"))
			}
			if effort := raw["effort"]; len(effort) > 0 {
				target.Effort = issues.text(effort, []any{"target", "effort"}, 1, 200, true)
			}
			patch.Target = &target
		}
	}
	if enabled := fields["enabled"]; len(enabled) > 0 {
		patch.Enabled = issues.boolean(enabled, []any{"enabled"})
	}
	return patch
}
