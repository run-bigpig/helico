package sources

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
	"helico/internal/protocol"
)

type Checkpoint struct {
	CreatedAt *int64   `json:"createdAt"`
	IDs       []string `json:"ids"`
}

func (boundary Checkpoint) valid() bool {
	if boundary.CreatedAt == nil || *boundary.CreatedAt < 0 || boundary.IDs == nil || len(boundary.IDs) > 10_000 {
		return false
	}
	for _, id := range boundary.IDs {
		if id == "" || protocol.ClipText(id, 500) != id {
			return false
		}
	}
	return true
}

type CommentOptions struct {
	Checkpoint   Checkpoint `json:"checkpoint"`
	Continuation *string    `json:"continuation"`
}

func (options CommentOptions) Valid() bool {
	return options.Checkpoint.valid() && (options.Continuation == nil || protocol.ClipText(*options.Continuation, 200_000) == *options.Continuation)
}

type commentImage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type sourceComment struct {
	ID        string         `json:"id"`
	Author    string         `json:"author"`
	CreatedAt *int64         `json:"createdAt"`
	UpdatedAt *int64         `json:"updatedAt"`
	URL       string         `json:"url"`
	Markdown  string         `json:"markdown"`
	Truncated bool           `json:"truncated"`
	Images    []commentImage `json:"images,omitempty"`
}

func (comment sourceComment) valid() bool {
	if comment.ID == "" || protocol.ClipText(comment.ID, 500) != comment.ID || protocol.ClipText(comment.Author, 500) != comment.Author ||
		comment.CreatedAt == nil || *comment.CreatedAt < 0 || comment.UpdatedAt != nil && *comment.UpdatedAt < 0 ||
		!protocol.WebURL(comment.URL, 4000) || protocol.ClipText(comment.Markdown, 50_000) != comment.Markdown || len(comment.Images) > 20 {
		return false
	}
	for _, image := range comment.Images {
		if image.ID == "" || protocol.ClipText(image.ID, 500) != image.ID || protocol.ClipText(image.Name, 4096) != image.Name {
			return false
		}
	}
	return true
}

type commentPage struct {
	CommentOptions
	Comments []sourceComment `json:"comments"`
}

func (page commentPage) valid(max int) bool {
	if !page.Valid() || page.Comments == nil || len(page.Comments) > max {
		return false
	}
	for _, comment := range page.Comments {
		if !comment.valid() {
			return false
		}
	}
	return true
}

func hasCommentState(raw json.RawMessage) bool {
	var page commentPage
	return json.Unmarshal(raw, &page) == nil && page.valid(10_000)
}

func (s *Service) IssueComments(ctx context.Context, ref Ref, key string, options CommentOptions) (any, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return nil, err
	}
	key, err = s.normalizeKey(ctx, connection, key)
	if err != nil {
		return nil, err
	}
	return s.comments(ctx, connection, key, options)
}

func (s *Service) comments(ctx context.Context, connection sourceConnection, key string, options CommentOptions) (commentPage, error) {
	if connection.provider.CommentSync != 1 {
		return commentPage{}, &plugin.Problem{Code: "comments-unsupported", Message: "source cannot list comments"}
	}
	raw, err := s.runIssueCall(ctx, connection, pluginv1.Operation_OPERATION_COMMENTS, map[string]any{
		"key": key, "checkpoint": options.Checkpoint, "continuation": options.Continuation,
	})
	if err != nil {
		return commentPage{}, err
	}
	var page commentPage
	if json.Unmarshal(raw, &page) != nil || !page.valid(100) {
		return commentPage{}, errors.New("invalid issue comments")
	}
	return page, nil
}
