package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"helico/internal/protocol"
)

type squadWorkRecord struct {
	ID             string  `json:"id"`
	MemberID       string  `json:"memberId"`
	ConversationID *string `json:"conversationId"`
	Instruction    string  `json:"instruction"`
	Capability     string  `json:"capability"`
	State          string  `json:"state"`
	Result         *string `json:"result"`
	Error          *string `json:"error"`
	Delivered      bool    `json:"delivered"`
	RetryOf        *string `json:"retryOf,omitempty"`
	CreatedAt      int64   `json:"createdAt"`
	UpdatedAt      int64   `json:"updatedAt"`
}

func squadWorkActive(work squadWorkRecord) bool {
	return work.State == "starting" || work.State == "running" || work.State == "awaiting"
}

type squadRunDelivery struct {
	ID      string   `json:"id"`
	WorkIDs []string `json:"workIds"`
	Text    string   `json:"text"`
}

type squadRunRecord struct {
	ID                   string            `json:"id"`
	TaskID               string            `json:"taskId"`
	Squad                squadRecord       `json:"squad"`
	LeaderConversationID *string           `json:"leaderConversationId"`
	State                string            `json:"state"`
	PermissionMode       string            `json:"permissionMode"`
	AllowBypass          bool              `json:"allowBypass"`
	Summary              *string           `json:"summary"`
	Delivery             *squadRunDelivery `json:"delivery"`
	Works                []squadWorkRecord `json:"works"`
	CreatedAt            int64             `json:"createdAt"`
	UpdatedAt            int64             `json:"updatedAt"`
	StopPending          bool              `json:"stopPending,omitempty"`
}

func (s *Server) latestSquadRun(ctx context.Context, taskID string) (*squadRunRecord, error) {
	raw, err := s.db.LatestSquadRun(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var run squadRunRecord
	err = json.Unmarshal(raw, &run)
	return &run, err
}

func (s *Server) readSquadRun(ctx context.Context, id string) (squadRunRecord, error) {
	var run squadRunRecord
	raw, err := s.db.SquadRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return run, protocol.Reject("squad-run-not-found", "团队运行不存在")
	}
	if err == nil {
		err = json.Unmarshal(raw, &run)
	}
	return run, err
}

func (s *Server) saveSquadRun(ctx context.Context, run squadRunRecord) error {
	run.UpdatedAt = time.Now().UnixMilli()
	if err := s.db.SaveSquadRun(ctx, run.ID, encodeJSON(run)); err != nil {
		return err
	}
	s.broadcast("squads.runChanged", map[string]any{"run": run})
	return nil
}

func (s *Server) squadRunHistory(ctx context.Context, method string, raw json.RawMessage) ([]squadRunRecord, error) {
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	var rows []json.RawMessage
	var err error
	if method == "squads.runs" {
		id, validationErr := parseTaskID(fields["id"])
		if validationErr != nil {
			return nil, validationErr
		}
		if _, err := s.db.Task(ctx, id); err != nil {
			return nil, err
		}
		rows, err = s.db.SquadRuns(ctx, id)
	} else {
		rows, err = s.db.ActiveSquadRuns(ctx)
	}
	if err != nil {
		return nil, err
	}
	runs := make([]squadRunRecord, len(rows))
	for index, row := range rows {
		if err := json.Unmarshal(row, &runs[index]); err != nil {
			return nil, err
		}
	}
	return runs, nil
}

func (s *Server) squadRoster(ctx context.Context, raw json.RawMessage) (*squadRunRecord, error) {
	input, err := parseConversationQuery(raw, false)
	if err != nil {
		return nil, err
	}
	conversation, err := s.db.Conversation(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if conversation.TaskID == nil && conversation.SquadRunID == nil {
		return nil, nil
	}
	s.squadWrites.Lock()
	defer s.squadWrites.Unlock()
	var data json.RawMessage
	if conversation.TaskID != nil {
		data, err = s.db.LatestSquadRun(ctx, *conversation.TaskID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
	} else {
		data, err = s.db.SquadRun(ctx, *conversation.SquadRunID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, protocol.Reject("squad-run-not-found", "团队运行不存在")
		}
	}
	if err != nil {
		return nil, err
	}
	var run squadRunRecord
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, err
	}
	if conversation.TaskID != nil && conversation.WorkspaceReadOnly && run.LeaderConversationID == nil && run.TaskID == *conversation.TaskID {
		data, err := s.db.SetSquadRunLeader(ctx, run.ID, conversation.ID, time.Now().UnixMilli())
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &run); err != nil {
			return nil, err
		}
		s.broadcast("squads.runChanged", map[string]any{"run": run})
	}
	return &run, nil
}
