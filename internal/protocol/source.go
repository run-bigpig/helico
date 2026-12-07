package protocol

import (
	"encoding/json"
	"net/url"
	"regexp"
)

var (
	SourceID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	IssueKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/#-]{0,159}$`)
)

// SourceAssignee is empty when the provider explicitly reports an unassigned work item.
type SourceAssignee struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type SourceProject struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type SourceIssue struct {
	Key               string          `json:"key"`
	Title             string          `json:"title"`
	URL               string          `json:"url"`
	Status            string          `json:"status"`
	StatusCategory    string          `json:"statusCategory"`
	Type              string          `json:"type"`
	Priority          *string         `json:"priority"`
	Project           *SourceProject  `json:"project,omitempty"`
	Assignee          *SourceAssignee `json:"assignee,omitempty"`
	DueAt             *int64          `json:"dueAt,omitempty"`
	UpdatedAt         *int64          `json:"updatedAt"`
	ConversationID    *string         `json:"conversationId,omitempty"`
	AutoInvestigation json.RawMessage `json:"autoInvestigation,omitempty"`
}

func (issue SourceIssue) Valid() bool {
	switch issue.StatusCategory {
	case "todo", "doing", "done", "unknown":
	default:
		return false
	}
	return IssueKey.MatchString(issue.Key) && WebURL(issue.URL, 2000) && ClipText(issue.Title, 200) == issue.Title &&
		ClipText(issue.Status, 100) == issue.Status && ClipText(issue.Type, 100) == issue.Type &&
		(issue.Priority == nil || ClipText(*issue.Priority, 100) == *issue.Priority) &&
		(issue.Project == nil || issue.Project.ID != "" && ClipText(issue.Project.ID, 160) == issue.Project.ID &&
			ClipText(issue.Project.Name, 200) == issue.Project.Name) &&
		(issue.Assignee == nil || ClipText(issue.Assignee.ID, 160) == issue.Assignee.ID && ClipText(issue.Assignee.Name, 100) == issue.Assignee.Name)
}

func WebURL(value string, limit int) bool {
	address, err := url.Parse(value)
	return err == nil && address.Host != "" && (address.Scheme == "https" || address.Scheme == "http") && ClipText(value, limit) == value
}

func ClipText(value string, limit int) string {
	units := 0
	for index, character := range value {
		units++
		if character >= 0x10000 {
			units++
		}
		if units > limit {
			return value[:index]
		}
	}
	return value
}

type SourceInboxFilters struct {
	Project  bool     `json:"project,omitempty"`
	Status   []string `json:"status,omitempty"`
	Priority bool     `json:"priority,omitempty"`
}

func (filters SourceInboxFilters) Valid() bool {
	if len(filters.Status) > 4 {
		return false
	}
	seen := make(map[string]bool, len(filters.Status))
	for _, category := range filters.Status {
		switch category {
		case "todo", "doing", "done", "unknown":
		default:
			return false
		}
		if seen[category] {
			return false
		}
		seen[category] = true
	}
	return filters.Project || len(filters.Status) > 0 || filters.Priority
}

type TaskSource struct {
	Provider string `json:"provider"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
	Key      string `json:"key"`
	URL      string `json:"url"`
}

type TaskImage struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type SourceSnapshot struct {
	InlineMarkdown  string            `json:"inlineMarkdown,omitempty"`
	ImageReferences map[string]string `json:"imageReferences,omitempty"`
	Markdown        string            `json:"markdown"`
	FetchedAt       int64             `json:"fetchedAt"`
	ImagesFetchedAt *int64            `json:"imagesFetchedAt,omitempty"`
	CommentState    json.RawMessage   `json:"commentState,omitempty"`
	Images          []TaskImage       `json:"images"`
}
