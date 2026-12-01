package sources

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/protocol"
)

func (s *Service) Import(ctx context.Context, ref Ref, key string, agent *string) (protocol.Task, error) {
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return protocol.Task{}, err
	}
	key, err = s.normalizeKey(ctx, connection, key)
	if err != nil {
		return protocol.Task{}, err
	}
	relations, err := s.db.SourceIssueRelations(ctx, ref.Provider, ref.Instance)
	if err != nil {
		return protocol.Task{}, err
	}
	if relations.Imported[key] {
		return protocol.Task{}, &plugin.Problem{Code: "already-imported", Message: key + " is already a task"}
	}
	detail, err := s.fetch(ctx, connection, key, true, false)
	if err != nil {
		return protocol.Task{}, err
	}
	source, err := json.Marshal(protocol.TaskSource{
		Provider: ref.Provider, Instance: ref.Instance, Name: connection.provider.Name, Key: detail.Issue.Key, URL: detail.Issue.URL,
	})
	if err != nil {
		return protocol.Task{}, err
	}
	snapshot, err := json.Marshal(detail.Snapshot)
	if err != nil {
		return protocol.Task{}, err
	}
	title := strings.TrimSpace(detail.Issue.Title)
	if title == "" {
		title = detail.Issue.Key
	}
	result, err := s.db.SaveTask(ctx, uuid.NewString(), true, func(task *protocol.Task, _ func(string) (protocol.Task, error)) error {
		if connection.state.ctx.Err() != nil {
			return &plugin.Problem{Code: "changing", Message: "source changed"}
		}
		task.Title, task.Agent, task.Source, task.SourceSnapshot = title, agent, source, snapshot
		return nil
	})
	if err == nil {
		s.NotifyInbox(ref)
	}
	return result, err
}

func (s *Service) Resync(ctx context.Context, taskID string) (protocol.Task, error) {
	found, err := s.db.Task(ctx, taskID)
	if err != nil {
		return protocol.Task{}, err
	}
	var source protocol.TaskSource
	if json.Unmarshal(found.Source, &source) != nil || source.Provider == "" || !protocol.IssueKey.MatchString(source.Key) {
		return protocol.Task{}, &plugin.Problem{Code: "not-configured", Message: "task has no source"}
	}
	ref := Ref{source.Provider, source.Instance}
	connection, err := s.requireSource(ctx, ref)
	if err != nil {
		return protocol.Task{}, err
	}
	detail, err := s.fetch(ctx, connection, source.Key, true, false)
	if err != nil {
		return protocol.Task{}, err
	}
	snapshot, err := json.Marshal(detail.Snapshot)
	if err != nil {
		return protocol.Task{}, err
	}
	if connection.state.ctx.Err() != nil {
		return protocol.Task{}, &plugin.Problem{Code: "changing", Message: "source changed"}
	}
	return s.db.SaveSourceSnapshot(ctx, found.ID, snapshot)
}
