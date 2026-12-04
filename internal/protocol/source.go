package protocol

import (
	"encoding/json"
	"regexp"

	"github.com/run-bigpig/helico-plugins/sdk/source"
)

var (
	SourceID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	IssueKey = source.IssueKey
)

type SourceIssue = source.Issue
type SourceProject = source.Project

func WebURL(value string, limit int) bool { return source.WebURL(value, limit) }

func ClipText(value string, limit int) string { return source.ClipText(value, limit) }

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
	Markdown        string          `json:"markdown"`
	FetchedAt       int64           `json:"fetchedAt"`
	ImagesFetchedAt *int64          `json:"imagesFetchedAt,omitempty"`
	CommentState    json.RawMessage `json:"commentState,omitempty"`
	Images          []TaskImage     `json:"images"`
}
