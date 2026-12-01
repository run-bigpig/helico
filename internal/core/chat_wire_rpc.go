package core

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"helico/internal/protocol"
	"helico/internal/store"
)

type wireStage struct {
	StageID   string  `json:"stageId"`
	Agent     *string `json:"agent"`
	StartedAt int64   `json:"startedAt"`
	EndedAt   *int64  `json:"endedAt"`
	Bytes     int64   `json:"bytes"`
	File      string  `json:"file"`
}

type wirePage struct {
	Stages  []wireStage `json:"stages"`
	StageID *string     `json:"stageId"`
	Entries []wireEntry `json:"entries"`
	Before  *int64      `json:"before"`
}

type wireEntries struct {
	ConversationID string      `json:"conversationId"`
	StageID        string      `json:"stageId"`
	Entries        []wireEntry `json:"entries"`
}

func (s *Server) wireLogCall(ctx context.Context, c *client, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "debug.wireUsage", "debug.clearWire":
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
		return s.manageWireFiles(method == "debug.clearWire", time.Time{})
	case "debug.wire":
		var issues taskParamIssues
		fields := issues.params(raw)
		if err := issues.err(); err != nil {
			return nil, err
		}
		id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
		var stage *string
		if value := fields["stageId"]; value != nil {
			stage = issues.text(value, []any{"stageId"}, 0, 0, false)
		}
		var before *int64
		if value := fields["before"]; value != nil {
			before = new(issues.integer(value, []any{"before"}, 0, 0))
		}
		if err := issues.err(); err != nil {
			return nil, err
		}
		if _, err := s.db.Conversation(ctx, id); err != nil {
			return nil, err
		}
		known, err := s.db.Stages(ctx, id)
		if err != nil {
			return nil, err
		}
		return s.conversationWirePage(id, derefText(stage), before, known)
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if fields == nil {
		return nil, issues.err()
	}
	id := issues.format(fields["id"], []any{"id"}, taskParamUUID, "uuid")
	if err := issues.err(); err != nil {
		return nil, err
	}
	if c == nil {
		return nil, invalid("expected a wire subscription connection")
	}
	if method == "debug.unwatchWire" {
		s.clientsMu.Lock()
		c.wireWatching.Delete(id)
		s.clientsMu.Unlock()
		return terminalOK, nil
	}
	if _, err := s.db.Conversation(ctx, id); err != nil {
		return nil, err
	}
	c.wireWatching.Store(id, true)
	return terminalOK, nil
}

func (s *Server) conversationWirePage(id, selected string, before *int64, known []store.ConversationStage) (wirePage, error) {
	s.wire.mu.Lock()
	defer s.wire.mu.Unlock()
	page := wirePage{Stages: []wireStage{}, Entries: []wireEntry{}}
	root, err := os.OpenRoot(s.wireRoot())
	if errors.Is(err, fs.ErrNotExist) {
		return page, nil
	}
	if err != nil {
		return page, err
	}
	defer root.Close()
	dir := path.Join(id, "wire")
	for _, part := range []string{id, dir} {
		info, err := root.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			return page, nil
		}
		if err != nil {
			return page, err
		}
	}
	files, err := wireFiles(root, dir)
	if err != nil {
		return page, err
	}
	stages := make(map[string]store.ConversationStage, len(known))
	for _, stage := range known {
		stages[stage.ID] = stage
	}
	for _, info := range files {
		stage := wireStage{StageID: strings.TrimSuffix(info.Name(), ".jsonl"), Bytes: info.Size(), File: filepath.Join(s.wireRoot(), id, "wire", info.Name())}
		if existing, found := stages[stage.StageID]; found {
			stage.Agent, stage.StartedAt, stage.EndedAt = optionalText(existing.Agent), existing.StartedAt, existing.EndedAt
		} else {
			stage.StartedAt = wireBirthTime(stage.File, info)
		}
		page.Stages = append(page.Stages, stage)
	}
	if len(page.Stages) == 0 {
		return page, nil
	}
	sort.SliceStable(page.Stages, func(i, j int) bool { return page.Stages[i].StartedAt > page.Stages[j].StartedAt })
	shown := page.Stages[0]
	for _, stage := range page.Stages {
		if stage.StageID == selected {
			shown = stage
			break
		}
	}
	page.StageID = &shown.StageID
	limit := shown.Bytes
	if before != nil {
		limit = min(limit, *before)
	}
	file, err := root.Open(path.Join(dir, shown.StageID+".jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return page, nil
	}
	if err != nil {
		return page, err
	}
	defer file.Close()
	page.Entries, page.Before, err = readWirePage(file, limit)
	return page, err
}

func (s *Server) notifyWire(conversation, stage string, entries []wireEntry) {
	frame := protocol.Notification{JSONRPC: "2.0", Method: "debug.wireEntries", Params: wireEntries{conversation, stage, entries}}
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()
	for c := range s.clients {
		if _, watching := c.wireWatching.Load(conversation); watching && !c.gateway {
			c.send(frame)
		}
	}
}
