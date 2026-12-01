package sources

import (
	"context"
	"strings"

	"helico/internal/protocol"
)

type Investigation struct {
	Source     protocol.TaskSource
	Title      string
	Preview    *IssuePreview
	connection sourceConnection
}

func (s *Service) Investigation(ctx context.Context, ref Ref, rawKey string) (Investigation, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return Investigation{}, err
	}
	key, err := s.normalizeKey(ctx, connection, rawKey)
	if err != nil {
		return Investigation{}, err
	}
	var issue protocol.SourceIssue
	s.mu.Lock()
	for _, known := range connection.state.found {
		if known.Key == key {
			issue = known
			break
		}
	}
	s.mu.Unlock()
	var first *IssuePreview
	if issue.Key == "" {
		detail, err := s.fetch(ctx, connection, key, false, true)
		if err != nil {
			return Investigation{}, err
		}
		first, issue = &detail, detail.Issue
	}
	title := strings.TrimSpace(issue.Title)
	if title == "" {
		title = issue.Key
	}
	return Investigation{
		Source: protocol.TaskSource{Provider: ref.Provider, Instance: ref.Instance, Name: connection.provider.Name, Key: issue.Key, URL: issue.URL},
		Title:  title, Preview: first, connection: connection,
	}, nil
}

func (s *Service) FetchInvestigation(ctx context.Context, issue Investigation, images bool) (IssuePreview, error) {
	return s.fetch(ctx, issue.connection, issue.Source.Key, images, false)
}

func (issue Investigation) Context() context.Context { return issue.connection.state.ctx }
